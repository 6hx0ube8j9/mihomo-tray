//go:build windows

package sys

import (
	"fmt"
	"path/filepath"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	hrCancelled = 0x800704C7

	fosNoChangeDir     = 0x00000008
	fosForceFileSystem = 0x00000040
	fosPathMustExist   = 0x00000800
	fosFileMustExist   = 0x00001000
	fosDontAddToRecent = 0x02000000

	sigdnFileSysPath = 0x80058000

	vtblModalWindowShow        = 3
	vtblFileDialogSetFileTypes = 4
	vtblFileDialogSetOptions   = 9
	vtblFileDialogGetOptions   = 10
	vtblFileDialogSetFolder    = 12
	vtblFileDialogSetTitle     = 17
	vtblFileDialogGetResult    = 20
	vtblShellItemGetDisplay    = 5
)

var (
	modShell32                    = windows.NewLazySystemDLL("shell32.dll")
	procSHCreateItemFromParsingNm = modShell32.NewProc("SHCreateItemFromParsingName")

	clsidFileOpenDialog = windows.GUID{
		Data1: 0xDC1C5A9C,
		Data2: 0xE88A,
		Data3: 0x4DDE,
		Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7},
	}
	iidIFileOpenDialog = windows.GUID{
		Data1: 0xD57C7288,
		Data2: 0xD4AD,
		Data3: 0x4768,
		Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60},
	}
	iidIShellItem = windows.GUID{
		Data1: 0x43826D1E,
		Data2: 0xE718,
		Data3: 0x42EE,
		Data4: [8]byte{0xBC, 0x55, 0xA1, 0xE2, 0x61, 0xC3, 0x7B, 0xFE},
	}
)

type FileFilter struct {
	Name string
	Spec string
}

type FileDialogOptions struct {
	OwnerHWND  uintptr
	Title      string
	InitialDir string
	Filters    []FileFilter
}

type comdlgFilterSpec struct {
	pszName *uint16
	pszSpec *uint16
}

func OpenFileDialog(opts FileDialogOptions) (string, bool, error) {
	var selected string
	var accepted bool

	err := withCOM(coinitApartmentThreaded|coinitDisableOle1DDE, func() error {
		dlg, err := createCOMObject(&clsidFileOpenDialog, &iidIFileOpenDialog)
		if err != nil {
			return fmt.Errorf("create file open dialog: %w", err)
		}
		defer dlg.release()

		applyDialogOptions(dlg)
		applyDialogTitle(dlg, opts.Title)
		applyDialogFilters(dlg, opts.Filters)
		applyDialogInitialDir(dlg, opts.InitialDir)

		hrShow, _, _ := syscall.SyscallN(dlg.method(vtblModalWindowShow), uintptr(unsafe.Pointer(dlg)), opts.OwnerHWND)
		if uint32(hrShow) == hrCancelled {
			return nil
		}
		if int32(hrShow) < 0 {
			return fmt.Errorf("show file open dialog: 0x%08x", uint32(hrShow))
		}

		path, err := readDialogResult(dlg)
		if err != nil {
			return err
		}
		selected = path
		accepted = path != ""
		return nil
	})
	if err != nil {
		return "", false, err
	}
	return selected, accepted, nil
}

func applyDialogOptions(dlg *comObject) {
	var currentOpts uint32
	_, _, _ = syscall.SyscallN(dlg.method(vtblFileDialogGetOptions), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&currentOpts)))
	newOpts := currentOpts | fosNoChangeDir | fosForceFileSystem | fosFileMustExist | fosPathMustExist | fosDontAddToRecent
	_, _, _ = syscall.SyscallN(dlg.method(vtblFileDialogSetOptions), uintptr(unsafe.Pointer(dlg)), uintptr(newOpts))
}

func applyDialogTitle(dlg *comObject, title string) {
	if title == "" {
		return
	}
	if titlePtr, err := windows.UTF16PtrFromString(title); err == nil {
		_, _, _ = syscall.SyscallN(dlg.method(vtblFileDialogSetTitle), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(titlePtr)))
	}
}

func applyDialogFilters(dlg *comObject, filters []FileFilter) {
	if len(filters) == 0 {
		return
	}
	specs := make([]comdlgFilterSpec, 0, len(filters))
	backing := make([][]uint16, 0, len(filters)*2)
	for _, f := range filters {
		nSlice, err1 := windows.UTF16FromString(f.Name)
		sSlice, err2 := windows.UTF16FromString(f.Spec)
		if err1 == nil && err2 == nil {
			backing = append(backing, nSlice, sSlice)
			specs = append(specs, comdlgFilterSpec{
				pszName: &nSlice[0],
				pszSpec: &sSlice[0],
			})
		}
	}
	if len(specs) == 0 {
		return
	}
	_, _, _ = syscall.SyscallN(
		dlg.method(vtblFileDialogSetFileTypes),
		uintptr(unsafe.Pointer(dlg)),
		uintptr(len(specs)),
		uintptr(unsafe.Pointer(&specs[0])),
	)
	runtime.KeepAlive(backing)
	runtime.KeepAlive(specs)
}

func applyDialogInitialDir(dlg *comObject, initialDir string) {
	if initialDir == "" {
		return
	}
	dirPtr, err := windows.UTF16PtrFromString(filepath.Clean(initialDir))
	if err != nil {
		return
	}
	var folderItem *comObject
	hrDir, _, _ := procSHCreateItemFromParsingNm.Call(
		uintptr(unsafe.Pointer(dirPtr)),
		0,
		uintptr(unsafe.Pointer(&iidIShellItem)),
		uintptr(unsafe.Pointer(&folderItem)),
	)
	if int32(hrDir) >= 0 && folderItem != nil {
		_, _, _ = syscall.SyscallN(dlg.method(vtblFileDialogSetFolder), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(folderItem)))
		folderItem.release()
	}
}

func readDialogResult(dlg *comObject) (string, error) {
	var resultItem *comObject
	hrRes, _, _ := syscall.SyscallN(dlg.method(vtblFileDialogGetResult), uintptr(unsafe.Pointer(dlg)), uintptr(unsafe.Pointer(&resultItem)))
	if int32(hrRes) < 0 || resultItem == nil {
		return "", fmt.Errorf("get file dialog result: 0x%08x", uint32(hrRes))
	}
	defer resultItem.release()

	var pszPath *uint16
	hrName, _, _ := syscall.SyscallN(
		resultItem.method(vtblShellItemGetDisplay),
		uintptr(unsafe.Pointer(resultItem)),
		sigdnFileSysPath,
		uintptr(unsafe.Pointer(&pszPath)),
	)
	if int32(hrName) < 0 || pszPath == nil {
		return "", fmt.Errorf("get file display name: 0x%08x", uint32(hrName))
	}
	defer coTaskMemFree(unsafe.Pointer(pszPath))

	return windows.UTF16PtrToString(pszPath), nil
}
