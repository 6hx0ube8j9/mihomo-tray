package ui

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"syscall"

	"github.com/tailscale/walk"
	. "github.com/tailscale/walk/declarative"
	"github.com/tailscale/win"

	"mihomo-tray/internal/domain"
)

const hostTitle = "SysTrayHost"

type Engine struct {
	ctx           context.Context
	cancel        context.CancelFunc
	baseDir       string
	commandCh     chan<- domain.UICommand
	stateNotifyCh <-chan struct{}
	getState      func() domain.UIState
	ReadyCh       chan struct{}

	uiThreadID uint32
	app        *walk.Application
	mw         *walk.MainWindow

	tray      *tray
	dashboard *dashboard
	modalMgr  *modalManager

	onShutdown  func()
	disposeOnce sync.Once
}

func NewEngine(ctx context.Context, cancel context.CancelFunc, baseDir string, cmdCh chan<- domain.UICommand, notifyCh <-chan struct{}, getState func() domain.UIState) *Engine {
	return &Engine{
		ctx:           ctx,
		cancel:        cancel,
		baseDir:       baseDir,
		commandCh:     cmdCh,
		stateNotifyCh: notifyCh,
		getState:      getState,
		ReadyCh:       make(chan struct{}),
	}
}

func (e *Engine) SetOnShutdown(fn func()) {
	e.onShutdown = fn
}

func (e *Engine) Run() error {
	app, err := walk.InitApp()
	if err != nil {
		return fmt.Errorf("初始化界面框架失败: %w", err)
	}
	e.uiThreadID = win.GetCurrentThreadId()
	e.app = app

	err = MainWindow{
		AssignTo: &e.mw,
		Title:    hostTitle,
		Icon:     resIDAppIcon,
		Visible:  false,
	}.Create()
	if err != nil {
		return fmt.Errorf("创建后台宿主窗口失败: %w", err)
	}

	e.hookShutdown()

	e.modalMgr = newModalManager()
	e.tray = newTray(e)
	e.dashboard = newDashboard(e)

	go e.listenState()
	close(e.ReadyCh)

	app.Run()
	e.disposeAll()

	return nil
}

func (e *Engine) Exit() {
	if e.cancel != nil {
		e.cancel()
	}
}

func (e *Engine) ShowProfileManager(state domain.UIState) {
	e.runOnUI(func() {
		if e.dashboard != nil {
			e.dashboard.updateState(state)
			e.dashboard.show()
		}
	})
}

func (e *Engine) ShowError(origin domain.ActionOrigin, title, message string) {
	if e.ctx.Err() != nil {
		return
	}
	if e.app == nil || e.modalMgr == nil {
		slog.Debug("UI 未就绪，已跳过弹窗", "title", title)
		return
	}

	go e.runOnUI(func() {
		key := "error|" + message
		if !e.modalMgr.tryAcquire(key) {
			return
		}
		defer e.modalMgr.release(key)

		showNativeMsgBox(e.ownerFor(origin), title, message, walk.MsgBoxOK|walk.MsgBoxIconError, func(hwnd win.HWND) {
			e.modalMgr.registerHWND(key, uintptr(hwnd))
		})
	})
}

func (e *Engine) ShowConfirm(origin domain.ActionOrigin, title, message string) bool {
	if e.modalMgr == nil || e.ctx.Err() != nil {
		return false
	}

	var result bool
	e.runOnUI(func() {
		key := "confirm|" + title + "|" + message
		if !e.modalMgr.tryAcquire(key) {
			return
		}
		defer e.modalMgr.release(key)

		res := showNativeMsgBox(e.ownerFor(origin), title, message, walk.MsgBoxOKCancel|walk.MsgBoxIconQuestion, func(hwnd win.HWND) {
			e.modalMgr.registerHWND(key, uintptr(hwnd))
		})
		result = (res == win.IDOK)
	})
	return result
}

func (e *Engine) ShowNotification(title, message string) {
	if e.ctx.Err() != nil || e.tray == nil {
		return
	}
	e.tray.showNotification(title, message)
}

func (e *Engine) runOnUI(fn func()) {
	if e.app == nil {
		return
	}

	if e.uiThreadID != 0 && win.GetCurrentThreadId() == e.uiThreadID {
		fn()
		return
	}

	if e.ctx.Err() != nil {
		return
	}

	done := make(chan struct{})
	e.app.Synchronize(func() {
		defer close(done)
		if e.ctx.Err() != nil {
			return
		}
		fn()
	})

	select {
	case <-done:
	case <-e.ctx.Done():
	}
}

func (e *Engine) postUI(fn func()) {
	if e.app == nil || e.ctx.Err() != nil {
		return
	}

	if e.uiThreadID != 0 && win.GetCurrentThreadId() == e.uiThreadID {
		fn()
		return
	}

	e.app.Synchronize(func() {
		if e.ctx.Err() != nil {
			return
		}
		fn()
	})
}

func (e *Engine) sendTrayCommand(action, payload string) {
	e.sendCommand(domain.UICommand{
		Action:  action,
		Payload: payload,
		Origin:  domain.OriginTray,
	})
}

func (e *Engine) sendDashboardCommand(action, payload string) {
	e.sendCommand(domain.UICommand{
		Action:  action,
		Payload: payload,
		Origin:  domain.OriginDashboard,
	})
}

func (e *Engine) sendCommand(cmd domain.UICommand) {
	select {
	case e.commandCh <- cmd:
	default:
		slog.Warn("指令队列已满，已忽略", "action", cmd.Action)
	}
}

func (e *Engine) runModalEditor(origin domain.ActionOrigin, key string, cfg editorConfig) bool {
	if e.ctx.Err() != nil {
		return false
	}
	if e.modalMgr == nil {
		slog.Debug("UI 未就绪，已跳过编辑器", "key", key)
		return false
	}

	var accepted bool
	e.runOnUI(func() {
		if !e.modalMgr.tryAcquire(key) {
			return
		}
		defer e.modalMgr.release(key)

		originalOnReady := cfg.OnReady
		cfg.OnReady = func(dlg *walk.Dialog) {
			e.modalMgr.registerHWND(key, uintptr(dlg.Handle()))
			if originalOnReady != nil {
				originalOnReady(dlg)
			}
		}

		accepted = runEditor(e.ownerFor(origin), cfg)
	})

	return accepted
}

func (e *Engine) hookShutdown() {
	if e.mw == nil || e.mw.Handle() == 0 {
		return
	}

	hwnd := e.mw.Handle()
	var prevWndProc uintptr
	var shutdownOnce sync.Once

	newWndProc := syscall.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		switch msg {
		case wmQueryEndSession:
			return 1

		case wmEndSession:
			if wParam != 0 {
				shutdownOnce.Do(func() {
					slog.Info("收到系统关机信号")
					if e.onShutdown != nil {
						e.onShutdown()
					}
				})
				win.PostQuitMessage(0)
			}
			return 0
		}

		if prevWndProc != 0 {
			return win.CallWindowProc(prevWndProc, h, msg, wParam, lParam)
		}
		return win.DefWindowProc(h, msg, wParam, lParam)
	})

	prevWndProc = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, newWndProc)
}

func (e *Engine) listenState() {
	shutdownUI := func() {
		if e.app != nil {
			e.app.Synchronize(func() {
				e.disposeAll()
				e.app.Exit(0)
			})
		}
	}

	for {
		select {
		case <-e.ctx.Done():
			shutdownUI()
			return

		case <-e.stateNotifyCh:
			if e.ctx.Err() != nil {
				shutdownUI()
				return
			}

			drained := false
			for !drained {
				select {
				case <-e.stateNotifyCh:
				default:
					drained = true
				}
			}

			if e.getState == nil || e.app == nil {
				continue
			}

			state := e.getState()
			e.runOnUI(func() {
				if e.tray != nil {
					e.tray.updateState(state)
				}
				if e.dashboard != nil {
					e.dashboard.updateState(state)
				}
			})
		}
	}
}

func (e *Engine) disposeAll() {
	e.disposeOnce.Do(func() {
		if e.dashboard != nil {
			e.dashboard.dispose()
			e.dashboard = nil
		}
		if e.tray != nil {
			e.tray.dispose()
		}
		if e.mw != nil {
			e.mw.Dispose()
			e.mw = nil
		}
	})
}

func (e *Engine) ownerFor(origin domain.ActionOrigin) walk.Form {
	if origin != domain.OriginDashboard {
		return nil
	}
	if e.dashboard != nil && e.dashboard.window != nil {
		hwnd := e.dashboard.window.Handle()
		if hwnd != 0 && win.IsWindowVisible(hwnd) && !win.IsIconic(hwnd) {
			return e.dashboard.window
		}
	}
	return nil
}