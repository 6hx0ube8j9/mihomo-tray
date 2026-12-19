// Package ui provides User32 API bindings and Win32 message constants
// required for thread-level message hooks and control styling.
package ui

import (
	"runtime"
	"syscall"
	"unsafe"
)

const (
	// Windows hook constants and flags
	whGetMessage = 3
	whCBT        = 5
	hcbtActivate = 5
	pmRemove     = 1

	// Window and control styles
	esWantReturn      = 0x1000
	wsExControlParent = 0x00010000
	bsDefPushButton   = 0x0001

	// Button messages
	bmSetStyle = 0x00F4
	bmClick    = 0x00F5

	// Session and display messages
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016
	wmDPIChanged      = 0x02E0

	// UIPI message filter actions
	msgfltAllow = 1

	// Message box flags
	mbSetForeground = 0x00010000
	mbTopMost       = 0x00040000
)

var (
	modUser32                       = syscall.NewLazyDLL("user32.dll")
	procSetWindowsHookExW           = modUser32.NewProc("SetWindowsHookExW")
	procUnhookWindowsHookEx         = modUser32.NewProc("UnhookWindowsHookEx")
	procCallNextHookEx              = modUser32.NewProc("CallNextHookEx")
	procRegisterWindowMessageW      = modUser32.NewProc("RegisterWindowMessageW")
	procChangeWindowMessageFilterEx = modUser32.NewProc("ChangeWindowMessageFilterEx")
)

func registerWindowMessage(name string) uint32 {
	ptr, err := syscall.UTF16PtrFromString(name)
	if err != nil || procRegisterWindowMessageW.Find() != nil {
		return 0
	}
	ret, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(ptr)))
	runtime.KeepAlive(ptr)
	return uint32(ret)
}

func allowWindowMessage(hwnd uintptr, msg uint32) {
	if hwnd == 0 || msg == 0 || procChangeWindowMessageFilterEx.Find() != nil {
		return
	}
	_, _, _ = procChangeWindowMessageFilterEx.Call(hwnd, uintptr(msg), msgfltAllow, 0)
}
