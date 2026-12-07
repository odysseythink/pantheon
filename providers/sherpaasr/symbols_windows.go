//go:build windows

package sherpaasr

import "golang.org/x/sys/windows"

// dlopen opens the sherpa-onnx shared library and returns a symbol resolver.
func dlopen(path string) func(name string) uintptr {
	dll := windows.NewLazySystemDLL(path)
	if err := dll.Load(); err != nil {
		return nil
	}
	return func(name string) uintptr {
		proc := dll.NewProc(name)
		if err := proc.Find(); err != nil {
			return 0
		}
		return proc.Addr()
	}
}
