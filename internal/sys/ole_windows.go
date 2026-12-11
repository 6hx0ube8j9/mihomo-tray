//go:build windows

package sys

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	coinitMultithreaded     = 0x0
	coinitApartmentThreaded = 0x2
	coinitDisableOle1DDE    = 0x4
	clsctxInprocServer      = 0x1

	sOK             = 0x00000000
	sFalse          = 0x00000001
	rpcEChangedMode = 0x80010106
	dispEException  = 0x80020009

	vtblUnknownRelease        = 2
	vtblUnknownQueryInterface = 0
	vtblDispatchGetIDsOfNames = 5
	vtblDispatchInvoke        = 6

	dispatchMethod      = 1
	dispatchPropertyGet = 2
	localeUserDefault   = 0x0400

	vtEmpty    = 0
	vtI4       = 3
	vtBSTR     = 8
	vtDispatch = 9
)

var (
	modOle32    = windows.NewLazySystemDLL("ole32.dll")
	modOleAut32 = windows.NewLazySystemDLL("oleaut32.dll")

	procCoInitializeEx   = modOle32.NewProc("CoInitializeEx")
	procCoUninitialize   = modOle32.NewProc("CoUninitialize")
	procCoCreateInstance = modOle32.NewProc("CoCreateInstance")
	procCoTaskMemFree    = modOle32.NewProc("CoTaskMemFree")

	procSysAllocString = modOleAut32.NewProc("SysAllocString")
	procSysFreeString  = modOleAut32.NewProc("SysFreeString")
	procVariantClear   = modOleAut32.NewProc("VariantClear")

	iidNull windows.GUID
)

type comObject struct {
	vtbl *uintptr
}

type oleVariant struct {
	vt  uint16
	_   [3]uint16
	val [2]uintptr
}

type oleDispParams struct {
	rgvarg            *oleVariant
	rgdispidNamedArgs *int32
	cArgs             uint32
	cNamedArgs        uint32
}

type oleExcepInfo struct {
	wCode             uint16
	wReserved         uint16
	bstrSource        *uint16
	bstrDescription   *uint16
	bstrHelpFile      *uint16
	dwHelpContext     uint32
	pvReserved        uintptr
	pfnDeferredFillIn uintptr
	scode             int32
}

type comError struct {
	hr   uint32
	desc string
}

func (e *comError) Error() string {
	if e.desc != "" {
		return fmt.Sprintf("%s (0x%08x)", e.desc, e.hr)
	}
	return fmt.Sprintf("0x%08x", e.hr)
}

func withCOM(coinit uint32, fn func() error) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hrInit, _, _ := procCoInitializeEx.Call(0, uintptr(coinit))
	switch uint32(hrInit) {
	case sOK, sFalse:
		defer procCoUninitialize.Call()
	case rpcEChangedMode:
	default:
		return fmt.Errorf("com init: 0x%08x", uint32(hrInit))
	}

	return fn()
}

func createCOMObject(clsid, iid *windows.GUID) (*comObject, error) {
	var obj *comObject
	hr, _, _ := procCoCreateInstance.Call(
		uintptr(unsafe.Pointer(clsid)),
		0,
		clsctxInprocServer,
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&obj)),
	)
	if int32(hr) < 0 || obj == nil {
		return nil, &comError{hr: uint32(hr)}
	}
	return obj, nil
}

func coTaskMemFree(ptr unsafe.Pointer) {
	if ptr != nil {
		_, _, _ = procCoTaskMemFree.Call(uintptr(ptr))
	}
}

func (o *comObject) method(index uintptr) uintptr {
	return *(*uintptr)(unsafe.Add(unsafe.Pointer(o.vtbl), index*unsafe.Sizeof(uintptr(0))))
}

func (o *comObject) queryInterface(iid *windows.GUID) (*comObject, error) {
	var target *comObject
	hr, _, _ := syscall.SyscallN(
		o.method(vtblUnknownQueryInterface),
		uintptr(unsafe.Pointer(o)),
		uintptr(unsafe.Pointer(iid)),
		uintptr(unsafe.Pointer(&target)),
	)
	if int32(hr) < 0 || target == nil {
		return nil, &comError{hr: uint32(hr)}
	}
	return target, nil
}

func (o *comObject) release() {
	if o != nil {
		_, _, _ = syscall.SyscallN(o.method(vtblUnknownRelease), uintptr(unsafe.Pointer(o)))
	}
}

func (o *comObject) callMethod(name string, args ...any) (oleVariant, error) {
	return o.invoke(dispatchMethod, name, args...)
}

func (o *comObject) getProperty(name string) (oleVariant, error) {
	return o.invoke(dispatchPropertyGet, name)
}

func (o *comObject) getDispID(name string) (int32, error) {
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return 0, err
	}

	var dispID int32
	hr, _, _ := syscall.SyscallN(
		o.method(vtblDispatchGetIDsOfNames),
		uintptr(unsafe.Pointer(o)),
		uintptr(unsafe.Pointer(&iidNull)),
		uintptr(unsafe.Pointer(&namePtr)),
		1,
		localeUserDefault,
		uintptr(unsafe.Pointer(&dispID)),
	)
	runtime.KeepAlive(namePtr)
	if int32(hr) < 0 {
		return 0, &comError{hr: uint32(hr)}
	}
	return dispID, nil
}

func (o *comObject) invoke(flags uint16, name string, args ...any) (oleVariant, error) {
	dispID, err := o.getDispID(name)
	if err != nil {
		return oleVariant{}, err
	}

	var dp oleDispParams
	var rev []oleVariant
	var allocs []uintptr
	if len(args) > 0 {
		rev = make([]oleVariant, len(args))
		for i, arg := range args {
			idx := len(args) - 1 - i
			switch v := arg.(type) {
			case nil:
				rev[idx] = oleVariant{vt: vtEmpty}
			case string:
				bstr, err := allocBSTR(v)
				if err != nil {
					freeBSTRs(allocs)
					return oleVariant{}, err
				}
				allocs = append(allocs, bstr)
				rev[idx] = oleVariant{vt: vtBSTR, val: [2]uintptr{bstr}}
			case int32:
				rev[idx] = oleVariant{vt: vtI4, val: [2]uintptr{uintptr(uint32(v))}}
			default:
				freeBSTRs(allocs)
				return oleVariant{}, fmt.Errorf("unsupported com argument type: %T", arg)
			}
		}
		dp.rgvarg = &rev[0]
		dp.cArgs = uint32(len(rev))
	}
	defer freeBSTRs(allocs)

	var result oleVariant
	var excep oleExcepInfo
	var argErr uint32

	hr, _, _ := syscall.SyscallN(
		o.method(vtblDispatchInvoke),
		uintptr(unsafe.Pointer(o)),
		uintptr(uint32(dispID)),
		uintptr(unsafe.Pointer(&iidNull)),
		localeUserDefault,
		uintptr(flags),
		uintptr(unsafe.Pointer(&dp)),
		uintptr(unsafe.Pointer(&result)),
		uintptr(unsafe.Pointer(&excep)),
		uintptr(unsafe.Pointer(&argErr)),
	)
	runtime.KeepAlive(rev)
	runtime.KeepAlive(&dp)

	if int32(hr) < 0 {
		result.clear()
		if uint32(hr) == dispEException {
			return oleVariant{}, excep.toError()
		}
		excep.free()
		return oleVariant{}, &comError{hr: uint32(hr)}
	}
	excep.free()
	return result, nil
}

func (v *oleVariant) clear() {
	if v.vt != vtEmpty {
		_, _, _ = procVariantClear.Call(uintptr(unsafe.Pointer(v)))
	}
}

func (v *oleVariant) dispatch() *comObject {
	if v.vt != vtDispatch {
		return nil
	}
	return *(**comObject)(unsafe.Pointer(&v.val[0]))
}

func (v *oleVariant) bstr() string {
	if v.vt != vtBSTR {
		return ""
	}
	ptr := *(**uint16)(unsafe.Pointer(&v.val[0]))
	return bstrToString(ptr)
}

func (e *oleExcepInfo) toError() error {
	if e.pfnDeferredFillIn != 0 {
		_, _, _ = syscall.SyscallN(e.pfnDeferredFillIn, uintptr(unsafe.Pointer(e)))
	}
	defer e.free()

	hr := uint32(e.scode)
	if hr == 0 {
		hr = dispEException
	}
	return &comError{
		hr:   hr,
		desc: strings.TrimSpace(bstrToString(e.bstrDescription)),
	}
}

func (e *oleExcepInfo) free() {
	if e.bstrSource != nil {
		_, _, _ = procSysFreeString.Call(uintptr(unsafe.Pointer(e.bstrSource)))
		e.bstrSource = nil
	}
	if e.bstrDescription != nil {
		_, _, _ = procSysFreeString.Call(uintptr(unsafe.Pointer(e.bstrDescription)))
		e.bstrDescription = nil
	}
	if e.bstrHelpFile != nil {
		_, _, _ = procSysFreeString.Call(uintptr(unsafe.Pointer(e.bstrHelpFile)))
		e.bstrHelpFile = nil
	}
}

func allocBSTR(s string) (uintptr, error) {
	ptr, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return 0, err
	}
	bstr, _, _ := procSysAllocString.Call(uintptr(unsafe.Pointer(ptr)))
	runtime.KeepAlive(ptr)
	if bstr == 0 {
		return 0, errors.New("SysAllocString failed")
	}
	return bstr, nil
}

func freeBSTRs(list []uintptr) {
	for _, b := range list {
		if b != 0 {
			_, _, _ = procSysFreeString.Call(b)
		}
	}
}

func bstrToString(ptr *uint16) string {
	if ptr == nil {
		return ""
	}
	return windows.UTF16PtrToString(ptr)
}
