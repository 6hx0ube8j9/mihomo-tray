//go:build windows

package sys

import (
	"fmt"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

var (
	procOpenClipboard              = modUser32.NewProc("OpenClipboard")
	procCloseClipboard             = modUser32.NewProc("CloseClipboard")
	procEmptyClipboard             = modUser32.NewProc("EmptyClipboard")
	procSetClipboardData           = modUser32.NewProc("SetClipboardData")
	procGetClipboardData           = modUser32.NewProc("GetClipboardData")
	procIsClipboardFormatAvailable = modUser32.NewProc("IsClipboardFormatAvailable")

	procGlobalAlloc   = modKernel32.NewProc("GlobalAlloc")
	procGlobalFree    = modKernel32.NewProc("GlobalFree")
	procGlobalLock    = modKernel32.NewProc("GlobalLock")
	procGlobalUnlock  = modKernel32.NewProc("GlobalUnlock")
	procGlobalSize    = modKernel32.NewProc("GlobalSize")
	procRtlMoveMemory = modKernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText         = 13     // CF_UNICODETEXT
	gmemMoveable          = 0x0002 // GMEM_MOVEABLE
	maxClipboardReadBytes = 1024 * 1024
)

func ReadFromClipboard() (string, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	if err := openClipboardWithRetry(8, 15*time.Millisecond); err != nil {
		return "", err
	}
	defer procCloseClipboard.Call()

	if avail, _, _ := procIsClipboardFormatAvailable.Call(uintptr(cfUnicodeText)); avail == 0 {
		return "", nil
	}

	hData, _, callErr := procGetClipboardData.Call(uintptr(cfUnicodeText))
	if hData == 0 {
		return "", fmt.Errorf("读取剪贴板数据失败: %w", callErr)
	}

	size, _, _ := procGlobalSize.Call(hData)
	if size < 2 {
		return "", nil
	}
	if size > maxClipboardReadBytes {
		size = maxClipboardReadBytes
	}

	ptr, _, callErr := procGlobalLock.Call(hData)
	if ptr == 0 {
		return "", fmt.Errorf("锁定剪贴板内存失败: %w", callErr)
	}
	defer procGlobalUnlock.Call(hData)

	u16 := make([]uint16, size/2)
	_, _, _ = procRtlMoveMemory.Call(uintptr(unsafe.Pointer(&u16[0])), ptr, uintptr(len(u16)*2))
	runtime.KeepAlive(u16)
	return syscall.UTF16ToString(u16), nil
}

func WriteToClipboard(text string) error {
	if text == "" {
		return nil
	}

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hMem, err := makeClipboardBuffer(text)
	if err != nil {
		return err
	}

	if err := openClipboardWithRetry(8, 15*time.Millisecond); err != nil {
		procGlobalFree.Call(hMem)
		return err
	}
	defer procCloseClipboard.Call()

	if r, _, callErr := procEmptyClipboard.Call(); r == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("清空剪贴板失败: %w", callErr)
	}

	if r, _, callErr := procSetClipboardData.Call(uintptr(cfUnicodeText), hMem); r == 0 {
		procGlobalFree.Call(hMem)
		return fmt.Errorf("写入剪贴板数据失败: %w", callErr)
	}

	return nil
}

func makeClipboardBuffer(text string) (uintptr, error) {
	u16, err := syscall.UTF16FromString(text)
	if err != nil {
		return 0, err
	}

	size := uintptr(len(u16) * 2)
	hMem, _, callErr := procGlobalAlloc.Call(gmemMoveable, size)
	if hMem == 0 {
		return 0, fmt.Errorf("分配剪贴板内存失败: %w", callErr)
	}

	ptr, _, callErr := procGlobalLock.Call(hMem)
	if ptr == 0 {
		procGlobalFree.Call(hMem)
		return 0, fmt.Errorf("锁定剪贴板内存失败: %w", callErr)
	}
	defer procGlobalUnlock.Call(hMem)

	_, _, _ = procRtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&u16[0])), size)
	runtime.KeepAlive(u16)
	return hMem, nil
}

func openClipboardWithRetry(attempts int, interval time.Duration) error {
	var lastErr error
	for i := 0; i < attempts; i++ {
		r, _, err := procOpenClipboard.Call(0)
		if r != 0 {
			return nil
		}
		lastErr = err
		if i < attempts-1 {
			time.Sleep(interval)
		}
	}
	return fmt.Errorf("打开剪贴板超时: %w", lastErr)
}
