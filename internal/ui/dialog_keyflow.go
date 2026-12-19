package ui

import (
	"log/slog"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/tailscale/walk"
	"github.com/tailscale/win"
)

type keyFlowContext struct {
	dlg        *walk.Dialog
	acceptHWND win.HWND
	cancelHWND win.HWND
	inputHWNDs []win.HWND
	inputs     []walk.Widget
	isTextEdit []bool
}

var (
	kfOnce       sync.Once
	kfCallback   uintptr
	kfStackMu    sync.Mutex
	kfStack      []*keyFlowContext
	activeHookID uintptr
)

func setupDialogKeyFlow(dlg *walk.Dialog, acceptPB, cancelPB *walk.PushButton) func() {
	ensureKeyFlowCallback()
	normalizeWindowHierarchy(dlg)

	inputs := collectInputs(dlg)
	var inputHWNDs []win.HWND
	var isTextEdit []bool

	for _, in := range inputs {
		inputHWNDs = append(inputHWNDs, in.Handle())
		_, ok := in.(*walk.TextEdit)
		isTextEdit = append(isTextEdit, ok)

		if ok {
			hwnd := in.Handle()
			style := win.GetWindowLong(hwnd, win.GWL_STYLE)
			if style&esWantReturn == 0 {
				win.SetWindowLong(hwnd, win.GWL_STYLE, style|esWantReturn)
				win.SetWindowPos(hwnd, 0, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_FRAMECHANGED)
			}
		}
	}

	dlg.Starting().Attach(func() {
		walk.App().Synchronize(func() {
			focusFirstInput(inputs)
		})
	})

	var acceptHWND win.HWND
	if acceptPB != nil {
		acceptHWND = acceptPB.Handle()
	}

	var cancelHWND win.HWND
	if cancelPB != nil {
		cancelHWND = cancelPB.Handle()
	}

	ctx := &keyFlowContext{
		dlg:        dlg,
		acceptHWND: acceptHWND,
		cancelHWND: cancelHWND,
		inputHWNDs: inputHWNDs,
		inputs:     inputs,
		isTextEdit: isTextEdit,
	}

	runtime.LockOSThread()

	kfStackMu.Lock()
	if len(kfStack) == 0 {
		tid := win.GetCurrentThreadId()
		hHook, _, err := procSetWindowsHookExW.Call(uintptr(whGetMessage), kfCallback, 0, uintptr(tid))
		if hHook == 0 {
			slog.Debug("安装窗口按键监听钩子失败", "tid", tid, "err", err)
		} else {
			activeHookID = hHook
		}
	}
	kfStack = append(kfStack, ctx)
	kfStackMu.Unlock()

	return func() {
		kfStackMu.Lock()
		for i := len(kfStack) - 1; i >= 0; i-- {
			if kfStack[i] == ctx {
				kfStack = append(kfStack[:i], kfStack[i+1:]...)
				break
			}
		}
		if len(kfStack) == 0 && activeHookID != 0 {
			procUnhookWindowsHookEx.Call(activeHookID)
			activeHookID = 0
		}
		kfStackMu.Unlock()

		runtime.UnlockOSThread()
	}
}

func ensureKeyFlowCallback() {
	kfOnce.Do(func() {
		kfCallback = syscall.NewCallback(keyFlowMessageProc)
	})
}

func keyFlowMessageProc(nCode int32, wParam uintptr, lParam unsafe.Pointer) (ret uintptr) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("窗口按键钩子异常", "panic", r)
			ret, _, _ = procCallNextHookEx.Call(0, uintptr(nCode), wParam, uintptr(lParam))
		}
	}()

	if nCode >= 0 && wParam == pmRemove && lParam != nil {
		kfStackMu.Lock()
		var ctx *keyFlowContext
		if len(kfStack) > 0 {
			ctx = kfStack[len(kfStack)-1]
		}
		kfStackMu.Unlock()

		if ctx != nil {
			pMsg := (*win.MSG)(lParam)
			hFocus := win.GetFocus()
			isOurFocus := hFocus == ctx.dlg.Handle() || win.IsChild(ctx.dlg.Handle(), hFocus)

			if pMsg.Message == win.WM_KEYDOWN && isOurFocus {
				isCtrl := win.GetKeyState(win.VK_CONTROL) < 0

				switch pMsg.WParam {
				case win.VK_ESCAPE:
					pMsg.Message = win.WM_NULL
					dlg := ctx.dlg
					walk.App().Synchronize(func() {
						if dlg.Handle() != 0 {
							dlg.Cancel()
						}
					})

				case win.VK_RETURN:
					if (pMsg.LParam & (1 << 30)) != 0 {
						pMsg.Message = win.WM_NULL
						break
					}

					switch {
					case ctx.acceptHWND != 0 && hFocus == ctx.acceptHWND:
						pMsg.Message = win.WM_NULL
						win.PostMessage(ctx.acceptHWND, bmClick, 0, 0)

					case ctx.cancelHWND != 0 && hFocus == ctx.cancelHWND:
						pMsg.Message = win.WM_NULL
						win.PostMessage(ctx.cancelHWND, bmClick, 0, 0)

					default:
						for i, hwnd := range ctx.inputHWNDs {
							if hFocus != hwnd && !win.IsChild(hwnd, hFocus) {
								continue
							}
							if ctx.isTextEdit[i] {
								if isCtrl && ctx.acceptHWND != 0 {
									pMsg.Message = win.WM_NULL
									win.PostMessage(ctx.acceptHWND, bmClick, 0, 0)
								}
								break
							}
							if isCtrl {
								if ctx.acceptHWND != 0 {
									pMsg.Message = win.WM_NULL
									win.PostMessage(ctx.acceptHWND, bmClick, 0, 0)
								}
								break
							}

							var next walk.Widget
							for j := i + 1; j < len(ctx.inputs); j++ {
								candidate := ctx.inputs[j]
								if candidate.Visible() && candidate.Enabled() {
									next = candidate
									break
								}
							}

							if next != nil {
								next.SetFocus()
								if nextLE, ok := next.(*walk.LineEdit); ok {
									nextLE.SetTextSelection(0, len([]rune(nextLE.Text())))
								}
							} else if ctx.acceptHWND != 0 {
								win.SetFocus(ctx.acceptHWND)
								win.SendMessage(ctx.acceptHWND, bmSetStyle, uintptr(bsDefPushButton), 1)
							}
							pMsg.Message = win.WM_NULL
							break
						}
					}

				case 'S':
					if isCtrl && ctx.acceptHWND != 0 {
						pMsg.Message = win.WM_NULL
						win.PostMessage(ctx.acceptHWND, bmClick, 0, 0)
					}
				}
			}
		}
	}

	ret, _, _ = procCallNextHookEx.Call(0, uintptr(nCode), wParam, uintptr(lParam))
	return ret
}

func collectInputs(container walk.Container) []walk.Widget {
	if container == nil || container.Children() == nil {
		return nil
	}
	var list []walk.Widget
	for i := 0; i < container.Children().Len(); i++ {
		child := container.Children().At(i)
		switch w := child.(type) {
		case *walk.LineEdit, *walk.TextEdit, *walk.NumberEdit:
			list = append(list, w)
		case walk.Container:
			list = append(list, collectInputs(w)...)
		}
	}
	return list
}

func focusFirstInput(inputs []walk.Widget) {
	for _, in := range inputs {
		if in.Visible() && in.Enabled() {
			in.SetFocus()
			if le, ok := in.(*walk.LineEdit); ok {
				textLen := len([]rune(le.Text()))
				le.SetTextSelection(0, textLen)
			}
			return
		}
	}
}

func normalizeWindowHierarchy(container walk.Container) {
	if container == nil || container.Children() == nil {
		return
	}

	children := container.Children()
	count := children.Len()

	for i := 0; i < count; i++ {
		child := children.At(i)
		hwnd := child.Handle()

		if c, ok := child.(walk.Container); ok {
			exStyle := win.GetWindowLong(hwnd, win.GWL_EXSTYLE)
			if exStyle&wsExControlParent == 0 {
				win.SetWindowLong(hwnd, win.GWL_EXSTYLE, exStyle|wsExControlParent)
				win.SetWindowPos(hwnd, 0, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOZORDER|win.SWP_FRAMECHANGED)
			}
			normalizeWindowHierarchy(c)
		}

		win.SetWindowPos(hwnd, win.HWND_BOTTOM, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_NOACTIVATE)
	}
}
