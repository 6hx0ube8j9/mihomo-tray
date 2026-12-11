//go:build windows

package sys

import (
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	vtblShellLinkSetWorkingDirectory = 9
	vtblShellLinkSetIconLocation     = 17
	vtblShellLinkSetPath             = 20

	vtblPersistFileSave = 6
)

var (
	clsidShellLink = windows.GUID{
		Data1: 0x00021401,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIShellLinkW = windows.GUID{
		Data1: 0x000214F9,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
	iidIPersistFile = windows.GUID{
		Data1: 0x0000010B,
		Data4: [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46},
	}
)

func CreateDesktopShortcut(name, targetPath, workDir string) error {
	name = strings.TrimSpace(name)
	if len(name) >= 4 && strings.EqualFold(name[len(name)-4:], ".lnk") {
		name = strings.TrimSpace(name[:len(name)-4])
	}
	targetPath = strings.TrimSpace(targetPath)
	if name == "" || strings.ContainsAny(name, `\/:*?"<>|`) || targetPath == "" {
		return errors.New("快捷方式参数无效")
	}

	targetPath = filepath.Clean(targetPath)
	if workDir = strings.TrimSpace(workDir); workDir != "" {
		workDir = filepath.Clean(workDir)
	}

	desktopDir, err := windows.KnownFolderPath(windows.FOLDERID_Desktop, windows.KF_FLAG_DEFAULT)
	if err != nil {
		return fmt.Errorf("获取桌面目录失败: %w", err)
	}

	linkPath := filepath.Join(desktopDir, name+".lnk")
	if err := withCOM(coinitApartmentThreaded|coinitDisableOle1DDE, func() error {
		link, err := createCOMObject(&clsidShellLink, &iidIShellLinkW)
		if err != nil {
			return err
		}
		defer link.release()

		if err := callCOMUTF16(link, vtblShellLinkSetPath, targetPath); err != nil {
			return err
		}
		if workDir != "" {
			if err := callCOMUTF16(link, vtblShellLinkSetWorkingDirectory, workDir); err != nil {
				return err
			}
		}
		if err := callCOMUTF16Arg(link, vtblShellLinkSetIconLocation, targetPath, 0); err != nil {
			return err
		}

		pf, err := link.queryInterface(&iidIPersistFile)
		if err != nil {
			return err
		}
		defer pf.release()

		return callCOMUTF16Arg(pf, vtblPersistFileSave, linkPath, 1) // fRemember = TRUE
	}); err != nil {
		return fmt.Errorf("写入桌面快捷方式失败: %w", err)
	}
	return nil
}

func callCOMUTF16(obj *comObject, vtblIdx uintptr, val string) error {
	ptr, err := windows.UTF16PtrFromString(val)
	if err != nil {
		return err
	}
	hr, _, _ := syscall.SyscallN(
		obj.method(vtblIdx),
		uintptr(unsafe.Pointer(obj)),
		uintptr(unsafe.Pointer(ptr)),
	)
	runtime.KeepAlive(ptr)
	if int32(hr) < 0 {
		return &comError{hr: uint32(hr)}
	}
	return nil
}

func callCOMUTF16Arg(obj *comObject, vtblIdx uintptr, val string, arg uintptr) error {
	ptr, err := windows.UTF16PtrFromString(val)
	if err != nil {
		return err
	}
	hr, _, _ := syscall.SyscallN(
		obj.method(vtblIdx),
		uintptr(unsafe.Pointer(obj)),
		uintptr(unsafe.Pointer(ptr)),
		arg,
	)
	runtime.KeepAlive(ptr)
	if int32(hr) < 0 {
		return &comError{hr: uint32(hr)}
	}
	return nil
}
