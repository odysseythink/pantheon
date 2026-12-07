//go:build windows

package sherpaasr

import (
	"syscall"
	"unsafe"
)

// LOAD_WITH_ALTERED_SEARCH_PATH makes dependency resolution search the
// loaded DLL's own directory first (LibDir holds onnxruntime.dll, cargs.dll
// and the C API library together — same strategy as the unix side's
// ordered sibling preload).
const loadWithAlteredSearchPath = 0x8

var (
	modkernel32              = syscall.NewLazyDLL("kernel32.dll")
	procLoadLibraryExW       = modkernel32.NewProc("LoadLibraryExW")
	procGetProcAddress       = modkernel32.NewProc("GetProcAddress")
	procFreeLibrary          = modkernel32.NewProc("FreeLibrary")
)

// dlopen opens the sherpa-onnx C API library and returns a symbol resolver.
func dlopen(path string) func(name string) uintptr {
	p16, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return nil
	}
	handle, _, _ := procLoadLibraryExW.Call(
		uintptr(unsafe.Pointer(p16)), 0, loadWithAlteredSearchPath)
	if handle == 0 {
		return nil
	}
	return func(name string) uintptr {
		n, err := syscall.BytePtrFromString(name)
		if err != nil {
			return 0
		}
		addr, _, _ := procGetProcAddress.Call(handle, uintptr(unsafe.Pointer(n)))
		return addr
	}
}

var _ = procFreeLibrary
