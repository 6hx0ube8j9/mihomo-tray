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
	dpiRefreshFastWait    = 300 * time.Millisecond
	dpiRefreshSlowWait    = 1000 * time.Millisecond
	taskbarRebuildWait    = 400 * time.Millisecond
)

type systemEventCallbacks struct {
	onShutdown       func()
	onDisplayChange  func(resetCache bool)
	onTaskbarCreated func()
}

type systemEventWatcher struct {
	cb       systemEventCallbacks
	disposed atomic.Bool

	mu           sync.Mutex
	fastTimer    *time.Timer
	slowTimer    *time.Timer
	taskbarTimer *time.Timer
	pendingReset bool
}

func attachSystemEventWatcher(hwnd win.HWND, cb systemEventCallbacks) *systemEventWatcher {
	if hwnd == 0 {
		return nil
	}

	w := &systemEventWatcher{cb: cb}
	taskbarCreatedMsg := registerWindowMessage(taskbarCreatedMsgName)
	allowWindowMessage(uintptr(hwnd), taskbarCreatedMsg)

	var prevWndProc uintptr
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
				w.scheduleDisplayRefresh(false)

			default:
				if taskbarCreatedMsg != 0 && msg == taskbarCreatedMsg {
					w.scheduleTaskbarRebuild()
				}
			}
		}

		if prevWndProc != 0 {
			return win.CallWindowProc(prevWndProc, h, msg, wParam, lParam)
		}
		return win.DefWindowProc(h, msg, wParam, lParam)
	})

	prevWndProc = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, newWndProc)
	return w
}

func (w *systemEventWatcher) scheduleDisplayRefresh(resetCache bool) {
	if w.disposed.Load() || w.cb.onDisplayChange == nil {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.disposed.Load() {
		return
	}
	if resetCache {
		w.pendingReset = true
	}

	if w.fastTimer != nil {
		w.fastTimer.Stop()
	}
	w.fastTimer = time.AfterFunc(dpiRefreshFastWait, func() {
		w.fireDisplayRefresh(false)
	})

	if w.slowTimer != nil {
		w.slowTimer.Stop()
	}
	w.slowTimer = time.AfterFunc(dpiRefreshSlowWait, func() {
		w.fireDisplayRefresh(true)
	})
}

func (w *systemEventWatcher) scheduleTaskbarRebuild() {
	if w.disposed.Load() {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.disposed.Load() {
		return
	}

	if w.cb.onTaskbarCreated != nil {
		if w.taskbarTimer != nil {
			w.taskbarTimer.Stop()
		}
		w.taskbarTimer = time.AfterFunc(taskbarRebuildWait, w.fireTaskbarCreated)
	}

	// Cancel the 300ms fast DPI pass so it does not run ahead of the 400ms rebuild,
	// while keeping the 1000ms slow pass to verify final DPI or retry a failed rebuild.
	if w.fastTimer != nil {
		w.fastTimer.Stop()
		w.fastTimer = nil
	}
	if w.cb.onDisplayChange != nil {
		w.pendingReset = true
		if w.slowTimer != nil {
			w.slowTimer.Stop()
		}
		w.slowTimer = time.AfterFunc(dpiRefreshSlowWait, func() {
			w.fireDisplayRefresh(true)
		})
	}
}

func (w *systemEventWatcher) fireTaskbarCreated() {
	if w.disposed.Load() || w.cb.onTaskbarCreated == nil {
		return
	}

	w.mu.Lock()
	if w.disposed.Load() {
		w.mu.Unlock()
		return
	}
	w.taskbarTimer = nil
	w.mu.Unlock()

	w.cb.onTaskbarCreated()
}

func (w *systemEventWatcher) fireDisplayRefresh(clearReset bool) {
	if w.disposed.Load() || w.cb.onDisplayChange == nil {
		return
	}

	w.mu.Lock()
	if w.disposed.Load() {
		w.mu.Unlock()
		return
	}
	resetCache := w.pendingReset
	if clearReset {
		w.pendingReset = false
	}
	w.mu.Unlock()

	w.cb.onDisplayChange(resetCache)
}

func (w *systemEventWatcher) dispose() {
	if w == nil || w.disposed.Swap(true) {
		return
	}

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.fastTimer != nil {
		w.fastTimer.Stop()
		w.fastTimer = nil
	}
	if w.slowTimer != nil {
		w.slowTimer.Stop()
		w.slowTimer = nil
	}
	if w.taskbarTimer != nil {
		w.taskbarTimer.Stop()
		w.taskbarTimer = nil
	}
	w.pendingReset = false
}
