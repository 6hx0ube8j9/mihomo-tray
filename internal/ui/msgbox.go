package ui

import (
	"log/slog"
	"runtime"
	"sync"
	"syscall"
	"unsafe"

	"github.com/tailscale/walk"
	"github.com/tailscale/win"

	"mihomo-tray/internal/sys"
)

const (
	dialogWindowClass = "#32770"

	dpiAwarenessContextPerMonitorAwareV2 = ^uintptr(3) // (DPI_AWARENESS_CONTEXT)-4

	mbTypeMask = 0x0000000F
	mbIconMask = 0x000000F0

	tdcbfOK     uint32 = 0x0001
	tdcbfYes    uint32 = 0x0002
	tdcbfNo     uint32 = 0x0004
	tdcbfCancel uint32 = 0x0008

	// MAKEINTRESOURCEW(-1..-3) zero-extended from uint16
	tdWarningIcon     uintptr = 0xFFFF
	tdErrorIcon       uintptr = 0xFFFE
	tdInformationIcon uintptr = 0xFFFD
)

type cbtHookContext struct {
	hHook       uintptr
	targetHWND  win.HWND
	topMost     bool
	onActivated func(hwnd win.HWND)
	centered    bool
}

var (
	procSetThreadDpiAwarenessContext = syscall.NewLazyDLL("user32.dll").NewProc("SetThreadDpiAwarenessContext")
	procTaskDialog                   = syscall.NewLazyDLL("comctl32.dll").NewProc("TaskDialog")

	cbtHookMu      sync.Mutex
	cbtHookMap     = make(map[uint32][]*cbtHookContext)
	cbtOnce        sync.Once
	globalCallback uintptr
)

func showNativeMsgBox(owner walk.Form, title, message string, style walk.MsgBoxStyle, onActivated func(hwnd win.HWND)) int {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if procSetThreadDpiAwarenessContext.Find() == nil {
		if prevCtx, _, _ := procSetThreadDpiAwarenessContext.Call(dpiAwarenessContextPerMonitorAwareV2); prevCtx != 0 {
			defer procSetThreadDpiAwarenessContext.Call(prevCtx)
		}
	}

	tid := win.GetCurrentThreadId()

	var targetHWND win.HWND
	var effectiveOwner walk.Form

	if owner != nil {
		ownerHWND := owner.Handle()
		if ownerHWND != 0 && win.IsWindowVisible(ownerHWND) && !win.IsIconic(ownerHWND) {
			targetHWND = ownerHWND

			hActive := win.GetForegroundWindow()
			if hActive == ownerHWND || win.IsChild(ownerHWND, hActive) {
				effectiveOwner = owner
			}
		}
	}

	topMost := effectiveOwner == nil
	if topMost {
		style |= walk.MsgBoxStyle(mbSetForeground | mbTopMost)
	}

	ctx := &cbtHookContext{
		targetHWND:  targetHWND,
		topMost:     topMost,
		onActivated: onActivated,
	}

	cbtHookMu.Lock()
	cbtHookMap[tid] = append(cbtHookMap[tid], ctx)
	cbtHookMu.Unlock()

	defer func() {
		cbtHookMu.Lock()
		stack := cbtHookMap[tid]
		for i := len(stack) - 1; i >= 0; i-- {
			if stack[i] == ctx {
				stack = append(stack[:i], stack[i+1:]...)
				break
			}
		}
		if len(stack) == 0 {
			delete(cbtHookMap, tid)
		} else {
			cbtHookMap[tid] = stack
		}
		cbtHookMu.Unlock()
	}()

	ensureCBTHookCallback()

	hHook, _, err := procSetWindowsHookExW.Call(uintptr(whCBT), globalCallback, 0, uintptr(tid))
	if hHook == 0 {
		slog.Debug("安装弹窗居中钩子失败", "tid", tid, "err", err)
	}
	ctx.hHook = hHook

	defer func() {
		if ctx.hHook != 0 {
			procUnhookWindowsHookEx.Call(ctx.hHook)
			ctx.hHook = 0
		}
	}()

	if style&walk.MsgBoxIconQuestion == walk.MsgBoxIconQuestion {
		win.MessageBeep(win.MB_ICONINFORMATION)
	}

	if res, ok := showTaskDialog(effectiveOwner, title, message, style); ok {
		return res
	}

	ctx.centered = false
	return walk.MsgBox(effectiveOwner, title, message, style)
}

func showTaskDialog(owner walk.Form, title, message string, style walk.MsgBoxStyle) (int, bool) {
	if procTaskDialog.Find() != nil {
		return 0, false
	}

	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return 0, false
	}
	msgPtr, err := syscall.UTF16PtrFromString(message)
	if err != nil {
		return 0, false
	}

	var ownerHWND win.HWND
	if owner != nil {
		ownerHWND = owner.Handle()
	}

	buttons := taskDialogButtons(style)
	iconRes := taskDialogIcon(style)

	var pressedBtn int32
	hr, _, _ := procTaskDialog.Call(
		uintptr(ownerHWND),
		0,
		uintptr(unsafe.Pointer(titlePtr)),
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(buttons),
		iconRes,
		uintptr(unsafe.Pointer(&pressedBtn)),
	)
	runtime.KeepAlive(titlePtr)
	runtime.KeepAlive(msgPtr)

	if hr != 0 {
		return 0, false
	}
	return int(pressedBtn), true
}

func taskDialogButtons(style walk.MsgBoxStyle) uint32 {
	switch uint32(style) & mbTypeMask {
	case uint32(walk.MsgBoxOKCancel):
		return tdcbfOK | tdcbfCancel
	case uint32(walk.MsgBoxYesNo):
		return tdcbfYes | tdcbfNo
	case uint32(walk.MsgBoxYesNoCancel):
		return tdcbfYes | tdcbfNo | tdcbfCancel
	default:
		return tdcbfOK
	}
}

func taskDialogIcon(style walk.MsgBoxStyle) uintptr {
	switch uint32(style) & mbIconMask {
	case uint32(walk.MsgBoxIconError):
		return tdErrorIcon
	case uint32(walk.MsgBoxIconWarning):
		return tdWarningIcon
	case uint32(walk.MsgBoxIconInformation), uint32(walk.MsgBoxIconQuestion):
		return tdInformationIcon
	default:
		return 0
	}
}

func runErrorDialog(owner walk.Form, title, message string) {
	showNativeMsgBox(owner, title, message, walk.MsgBoxOK|walk.MsgBoxIconError, nil)
}

func runConfirmDialog(owner walk.Form, title, message string) bool {
	res := showNativeMsgBox(owner, title, message, walk.MsgBoxOKCancel|walk.MsgBoxIconQuestion, nil)
	return res == win.IDOK
}

func ensureCBTHookCallback() {
	cbtOnce.Do(func() {
		globalCallback = syscall.NewCallback(cbtHookProc)
	})
}

func cbtHookProc(nCode, wParam, lParam uintptr) uintptr {
	tid := win.GetCurrentThreadId()

	cbtHookMu.Lock()
	var ctx *cbtHookContext
	if stack := cbtHookMap[tid]; len(stack) > 0 {
		ctx = stack[len(stack)-1]
	}
	cbtHookMu.Unlock()

	if ctx != nil && int32(nCode) == hcbtActivate && !ctx.centered {
		msgBoxHwnd := win.HWND(wParam)
		if msgBoxHwnd != 0 &&
			msgBoxHwnd != ctx.targetHWND &&
			sys.GetWindowClassName(uintptr(msgBoxHwnd)) == dialogWindowClass {
			ctx.centered = true
			sys.CenterWindowOnOwner(uintptr(msgBoxHwnd), uintptr(ctx.targetHWND))
			if ctx.topMost {
				win.SetWindowPos(msgBoxHwnd, win.HWND_TOPMOST, 0, 0, 0, 0, win.SWP_NOMOVE|win.SWP_NOSIZE|win.SWP_SHOWWINDOW)
				sys.ActivateWindow(uintptr(msgBoxHwnd))
			}

			if ctx.onActivated != nil {
				ctx.onActivated(msgBoxHwnd)
			}
		}
	}

	var hHook uintptr
	if ctx != nil {
		hHook = ctx.hHook
	}
	ret, _, _ := procCallNextHookEx.Call(hHook, nCode, wParam, lParam)
	return ret
}
