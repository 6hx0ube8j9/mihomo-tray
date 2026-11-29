//go:build ignore

// Legacy fallback that subclasses walk.MainWindow via GWLP_WNDPROC to intercept
// WM_CLOSE and hide the window (SW_HIDE) instead of terminating the app.
// Currently replaced by SetExitOnClose(false) + Closing().
//
// Usage if re-enabled:
//  1. Remove the "//go:build ignore" directive above.
//  2. Call patch := ApplyHideOnClosePatch(mw) after creating the MainWindow.
//  3. Call patch.Remove(mw) before mw.Dispose().

package ui

import (
	"syscall"

	"github.com/tailscale/walk"
	"github.com/tailscale/win"
)

// WindowHidePatch holds the WndProc subclassing state for safe restoration.
type WindowHidePatch struct {
	wndProcCb  uintptr
	oldWndProc uintptr
}

// ApplyHideOnClosePatch subclasses mw via GWLP_WNDPROC to intercept WM_CLOSE
// at the top of the message chain and hide the window instead of closing it.
func ApplyHideOnClosePatch(mw *walk.MainWindow) *WindowHidePatch {
	if mw == nil || mw.Handle() == 0 {
		return nil
	}
	patch := &WindowHidePatch{}
	hwnd := mw.Handle()

	patch.wndProcCb = syscall.NewCallback(func(h win.HWND, msg uint32, wParam, lParam uintptr) uintptr {
		if msg == win.WM_CLOSE {
			win.ShowWindow(h, win.SW_HIDE)
			return 0
		}

		oldProc := patch.oldWndProc
		if msg == win.WM_NCDESTROY {
			if patch.oldWndProc != 0 {
				win.SetWindowLongPtr(h, win.GWLP_WNDPROC, patch.oldWndProc)
				patch.oldWndProc = 0
			}
		}

		return win.CallWindowProc(oldProc, h, msg, wParam, lParam)
	})

	patch.oldWndProc = win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, patch.wndProcCb)
	return patch
}

// Remove restores the original WndProc prior to explicit window disposal.
func (p *WindowHidePatch) Remove(mw *walk.MainWindow) {
	if p == nil || mw == nil {
		return
	}
	hwnd := mw.Handle()
	if hwnd != 0 && p.oldWndProc != 0 {
		win.SetWindowLongPtr(hwnd, win.GWLP_WNDPROC, p.oldWndProc)
		p.oldWndProc = 0
	}
}
