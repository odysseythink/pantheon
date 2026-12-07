//go:build !windows

package sherpaasr

import "github.com/ebitengine/purego"

// dlopen opens the sherpa-onnx shared library and returns a symbol resolver.
func dlopen(path string) func(name string) uintptr {
	handle, err := purego.Dlopen(path, purego.RTLD_NOW)
	if err != nil {
		return nil
	}
	return func(name string) uintptr {
		addr, err := purego.Dlsym(handle, name)
		if err != nil {
			return 0
		}
		return addr
	}
}
