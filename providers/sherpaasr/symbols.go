package sherpaasr

import (
	"fmt"
	"unsafe"

	"github.com/ebitengine/purego"
)

// symbolTable wraps dlsym lookups against the sherpa-onnx library.
// (查表仅在识别器初始化的单 goroutine 中发生，无需加锁。)
type symbolTable struct {
	syms  func(name string) uintptr
	cache map[string]uintptr
}

// loadSymbols opens the shared library (unix via purego.Dlopen with ordered
// sibling preloads, Windows via LoadLibraryExW's altered search path — both
// so the C API library's libonnxruntime / libcargs dependencies resolve from
// LibDir).
func loadSymbols(path string) (symbolTable, error) {
	open := dlopen(path)
	if open == nil {
		return symbolTable{}, fmt.Errorf("sherpaasr: dlopen failed: %s", path)
	}
	return symbolTable{syms: open, cache: map[string]uintptr{}}, nil
}

// must resolves a symbol or panics with a descriptive error (the call sites
// above treat every symbol as required).
func (t *symbolTable) must(name string) uintptr {
	if addr, ok := t.cache[name]; ok {
		return addr
	}
	addr := t.syms(name)
	if addr == 0 {
		panic("sherpaasr: symbol not exported: " + name)
	}
	t.cache[name] = addr
	return addr
}

// callPtr invokes a C function returning a pointer.
func callPtr(fn uintptr, args ...uintptr) uintptr {
	r1, _, _ := purego.SyscallN(fn, args...)
	return r1
}

// callVoid invokes a C function returning void.
func callVoid(fn uintptr, args ...uintptr) { purego.SyscallN(fn, args...) }

// callInt invokes a C function returning an int.
func callInt(fn uintptr, args ...uintptr) int {
	r1, _, _ := purego.SyscallN(fn, args...)
	return int(r1)
}

// floatPtr returns a pointer usable in a SyscallN arg list.
func floatPtr(samples []float32) unsafe.Pointer {
	return unsafe.Pointer(unsafe.SliceData(samples))
}

// cStringAt reads a NUL-terminated UTF-8 string owned by the C library.
func cStringAt(p uintptr) string {
	if p == 0 {
		return ""
	}
	ptr := *(*unsafe.Pointer)(unsafe.Pointer(&p))
	var end uintptr
	for ; ; end++ {
		if *(*byte)(unsafe.Add(ptr, end)) == 0 {
			break
		}
	}
	return string(unsafe.Slice((*byte)(ptr), end))
}

// configBytes marshals RecognizerConfig into the C
// SherpaOnnxOnlineRecognizerConfig layout. v0 stub — the layout must be
// copied from the exact sherpa-onnx c-api.h shipping with the runtime
// (struct is value-type nested; field order matters). Returns nil until
// pinned.
func configBytes(cfg RecognizerConfig) []byte { return nil }
