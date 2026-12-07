//go:build !windows

package sherpaasr

import (
	"path/filepath"
	"sort"
	"strings"

	"github.com/ebitengine/purego"
)

// depGlobs lists sibling dependency patterns of the C API library, in the
// order dlopen must load them (ORT first — the C API lib references it via
// @rpath, and an already-loaded image dedups the lookup; empirically verified
// on darwin: preload ort → libcargs → c-api resolves cleanly).
func depGlobs() []string {
	switch {
	case strings.Contains(LibName(), ".dylib"):
		return []string{"libonnxruntime*.dylib", "libcargs.dylib"}
	default:
		return []string{"libonnxruntime.so*", "libcargs.so*"}
	}
}

// dlopen preloads sibling dependencies then opens the C API library,
// returning a symbol resolver (nil when the main library fails to load).
func dlopen(path string) func(name string) uintptr {
	dir := filepath.Dir(path)
	for _, pattern := range depGlobs() {
		matches, _ := filepath.Glob(filepath.Join(dir, pattern))
		sort.Strings(matches)
		for _, dep := range matches {
			// Dependency load failures are non-fatal: the rpath resolution
			// may still succeed for builds that embed RPATH ($ORIGIN).
			_, _ = purego.Dlopen(dep, purego.RTLD_LAZY)
		}
	}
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
