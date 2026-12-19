package ui

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/tailscale/win"
)

const (
	taskbarCreatedMsgName = "TaskbarCreated"
	dpiRefreshWait        = 800 * time.Millisecond
	taskbarRebuildWait    = 1000 * time.Millisecond
)

type systemEventCallbacks struct {
	onShutdown       func()
	onDisplayChange  func()
	onTaskbarCreated func()
}

type systemEventWatcher struct {
	hwnd        win.HWND
	prevWndProc uintptr
	cb          systemEventCallbacks
	disposed    atomic.Bool

	mu           sync.Mutex
	displayTimer *time.Timer
	displayGen   uint64
	taskbarTimer *time.Timer
	taskbarGen   uint64
}

func attachSystemEventWatcher(hwnd win.HWND, cb systemEventCallbacks) *systemEventWatcher {
	if hwnd == 0 {
		return nil
	}

	w := &systemEventWatcher{
		hwnd: hwnd,
		cb:   cb,
	}
	taskbarCreatedMsg := registerWindowMessage(taskbarCreatedMsgName)
	allowWindowMessage(uintptr(hwnd), taskbarCreatedMsg)

	var shutdownOnce sync.Once

	newWndProc := syscall.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		if !w.disposed.Load() {
			switch msg {
			case wmQueryEndSession:
				return 1

			case wmEndSession:
				if wParam != 0 {
					shutdownOnce.Do(func() {
						slog.Info("收到系统关机信号")
						if w.cb.onShutdown != nil {
							w.cb.onShutdown()
						}
					})
					win.PostQuitMessage(0)
				}
				return 0

			case wmDPIChanged, win.WM_DISPLAYCHANGE, win.WM_SETTINGCHANGE:
				w.scheduleDisplayRefresh()

			default:
				if taskbarCreatedMsg != 0 && msg == taskbarCreatedMsg {
					w.scheduleTaskbarRebuild()
				}
			}
		}

		if w.prevWndProc != 0 {
			return win.CallWindowProc(w.prevWndProc, h, msg, wParam, lParam)
		}
		return win.DefWindowProc(h, msg, wParam, lParam)
	})

	w.prevWndProc = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, newWndProc)
	return w
}

func (w *systemEventWatcher) scheduleDisplayRefresh() {
	if w.disposed.Load() || w.cb.onDisplayChange == nil {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.disposed.Load() || w.taskbarTimer != nil {
		return
	}

	if w.displayTimer != nil {
		w.displayTimer.Stop()
	}
	w.displayGen++
	gen := w.displayGen
	w.displayTimer = time.AfterFunc(dpiRefreshWait, func() {
		w.fireDisplayRefresh(gen)
	})
}

func (w *systemEventWatcher) scheduleTaskbarRebuild() {
	if w.disposed.Load() || w.cb.onTaskbarCreated == nil {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.disposed.Load() {
		return
	}

	if w.displayTimer != nil {
		w.displayTimer.Stop()
		w.displayTimer = nil
	}
	w.displayGen++

	if w.taskbarTimer != nil {
		w.taskbarTimer.Stop()
	}
	w.taskbarGen++
	gen := w.taskbarGen
	w.taskbarTimer = time.AfterFunc(taskbarRebuildWait, func() {
		w.fireTaskbarCreated(gen)
	})
}

func (w *systemEventWatcher) fireDisplayRefresh(gen uint64) {
	w.mu.Lock()
	if w.disposed.Load() || w.displayGen != gen {
		w.mu.Unlock()
		return
	}
	w.displayTimer = nil
	w.mu.Unlock()

	if w.cb.onDisplayChange != nil {
		w.cb.onDisplayChange()
	}
}

func (w *systemEventWatcher) fireTaskbarCreated(gen uint64) {
	w.mu.Lock()
	if w.disposed.Load() || w.taskbarGen != gen {
		w.mu.Unlock()
		return
	}
	w.taskbarTimer = nil
	w.mu.Unlock()

	if w.cb.onTaskbarCreated != nil {
		w.cb.onTaskbarCreated()
	}
}

func (w *systemEventWatcher) dispose() {
	if w == nil || w.disposed.Swap(true) {
		return
	}

	if w.hwnd != 0 && w.prevWndProc != 0 {
		win.SetWindowLongPtr(w.hwnd, win.GWLP_WNDPROC, w.prevWndProc)
		w.hwnd = 0
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	w.displayGen++
	if w.displayTimer != nil {
		w.displayTimer.Stop()
		w.displayTimer = nil
	}

	w.taskbarGen++
	if w.taskbarTimer != nil {
		w.taskbarTimer.Stop()
		w.taskbarTimer = nil
	}
}
