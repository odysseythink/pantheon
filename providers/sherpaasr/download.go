// Download bootstrap for sherpaasr: fetches the sherpa-onnx shared C API
// library and a streaming zipformer model from the official GitHub releases
// (with public proxy mirrors for CN networks) into LibDir.
//
// Version pin: library archives come from the same release tag the config
// layout in sherpaasr.go was marshaled against (v1.10.30); upgrading the
// runtime requires re-pinning cOnlineRecognizerConfig — see the layout test.
//
// Archive contents (verified for v1.10.30 osx-universal2-shared and
// asr-models/sherpa-onnx-streaming-zipformer-zh-14M-2023-02-23):
//
//	<root>/lib/libsherpa-onnx-c-api.dylib  (+ libonnxruntime, libcargs)
//	<root>/{tokens.txt,encoder-*.onnx,decoder-*.onnx,joiner-*.onnx,test_wavs/*.wav}
package sherpaasr

import (
	"archive/tar"
	"compress/bzip2"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// sherpaVersion pins the library release tag (must match the config layout).
const sherpaVersion = "1.10.30"

// Overridable for tests and private deployments.
var (
	releaseBase    = "https://github.com/k2-fsa/sherpa-onnx/releases/download"
	archiveMirrors = []string{"", "https://gh-proxy.com/", "https://ghproxy.net/"}
	dlUserAgent    = "pantheon-sherpaasr-download"
)

// Model is one ASR catalog entry.
type Model struct {
	ID     string // stable cache key (also the model dir name)
	Asset  string // release asset path: <tag>/<file>.tar.bz2
	SizeMB int
}

// DefaultModel is the streaming zipformer zh-14M (Chinese, 14M params, fp32
// + int8 onnx + tokens + test wavs). The bilingual 2023-02-20 model is the
// next candidate once BOKI needs zh+en; it is ~511MB so the small model
// stays the default e2e/install target.
var DefaultModel = Model{
	ID:     "sherpa/zipformer-zh-14M-2023-02-23",
	Asset:  "asr-models/sherpa-onnx-streaming-zipformer-zh-14M-2023-02-23.tar.bz2",
	SizeMB: 74,
}

// ModelDir is where a model's extracted files live.
func ModelDir(root, modelID string) string {
	return filepath.Join(LibDir(root), "models", filepath.Base(modelID))
}

// manifest records the resolved archive paths so RecognizerConfig can be
// rebuilt without re-scanning.
type manifest struct {
	Tokens  string `json:"tokens"`
	Encoder string `json:"encoder"`
	Decoder string `json:"decoder"`
	Joiner  string `json:"joiner"`
}

// runtimeAsset returns the shared-library release asset for this platform.
func runtimeAsset() string {
	tag := "v" + sherpaVersion
	switch runtime.GOOS {
	case "windows":
		return tag + "/sherpa-onnx-v" + sherpaVersion + "-win-x64-shared.tar.bz2"
	case "darwin":
		return tag + "/sherpa-onnx-v" + sherpaVersion + "-osx-universal2-shared.tar.bz2"
	default:
		if runtime.GOARCH == "arm64" {
			return "" // no aarch64 shared build published for v1.10.30
		}
		return tag + "/sherpa-onnx-v" + sherpaVersion + "-linux-x64-shared.tar.bz2"
	}
}

// ProgressFn receives bytes downloaded so far; total may be zero.
type ProgressFn func(downloaded, total int64)

// DownloadLibrary fetches and extracts the sherpa-onnx shared library into
// LibDir (idempotent: skips when LibName is already present).
func DownloadLibrary(ctx context.Context, root string, onProgress ProgressFn) error {
	if DepsAvailable(root) {
		return nil
	}
	asset := runtimeAsset()
	if asset == "" {
		return fmt.Errorf("sherpaasr: no shared library asset for %s/%s %s", runtime.GOOS, runtime.GOARCH, sherpaVersion)
	}
	libDir := LibDir(root)
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		return err
	}
	// Keep every file under the archive's lib/ (ort + cargs + c-api stay
	// together so dependency resolution finds them; extra dylibs are small).
	accept := func(name string) bool {
		return strings.Contains(name, "/lib/") && isLibFile(name)
	}
	destFor := func(name string) string { return filepath.Join(libDir, filepath.Base(name)) }
	return fetchArchive(ctx, releaseURL(asset), libDir, accept, destFor, func(base string) bool {
		return base == LibName()
	}, onProgress)
}

// DownloadModel fetches and extracts the ASR model into ModelDir and writes
// the path manifest (idempotent).
func DownloadModel(ctx context.Context, root, modelID string, onProgress ProgressFn) error {
	m := DefaultModel
	if modelID != m.ID {
		return fmt.Errorf("sherpaasr: model not in catalog: %s", modelID)
	}
	dir := ModelDir(root, m.ID)
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// tokens + all onnx (fp32 preferred at resolve time) + test wavs for e2e.
	accept := func(name string) bool {
		base := filepath.Base(name)
		switch {
		case base == "tokens.txt":
			return true
		case strings.HasSuffix(base, ".onnx"):
			return strings.HasPrefix(base, "encoder-") || strings.HasPrefix(base, "decoder-") ||
				strings.HasPrefix(base, "joiner-")
		case strings.Contains(name, "/test_wavs/") && strings.HasSuffix(base, ".wav"):
			return true
		}
		return false
	}
	destFor := func(name string) string { return filepath.Join(dir, filepath.Base(name)) }
	if err := fetchArchive(ctx, releaseURL(m.Asset), dir, accept, destFor, nil, onProgress); err != nil {
		return err
	}
	mf, err := resolveManifest(dir)
	if err != nil {
		return err
	}
	blob, err := json.Marshal(mf)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "manifest.json"), blob, 0o644)
}

// ResolveModel rebuilds a RecognizerConfig from the downloaded manifest.
func ResolveModel(root, modelID string) (RecognizerConfig, error) {
	dir := ModelDir(root, modelID)
	mf, err := resolveManifest(dir)
	if err != nil {
		return RecognizerConfig{}, err
	}
	abs := func(rel string) string {
		if filepath.IsAbs(rel) {
			return rel
		}
		return filepath.Join(dir, rel)
	}
	return RecognizerConfig{
		TokensFile:     abs(mf.Tokens),
		EncoderFile:    abs(mf.Encoder),
		DecoderFile:    abs(mf.Decoder),
		JoinerFile:     abs(mf.Joiner),
		SampleRate:     16000,
		NumThreads:     2,
		DecodingMethod: "modified_beam_search",
		Rule1MinTrailingSilence: 2.4,
		Rule2MinTrailingSilence: 1.2,
		Rule3MinUtteranceLength: 20,
	}, nil
}

// resolveManifest scans a model dir and picks fp32 onnx over int8.
func resolveManifest(dir string) (manifest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return manifest{}, err
	}
	mf := manifest{}
	pick := func(dst *string, prefix string) {
		if *dst != "" {
			return // first hit wins; zip the sort order to prefer fp32
		}
		var cands []string
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".onnx") {
				continue
			}
			cands = append(cands, name)
		}
		sortOnnx(cands)
		if len(cands) > 0 {
			*dst = cands[0]
		}
	}
	for _, e := range entries {
		if e.Name() == "tokens.txt" {
			mf.Tokens = e.Name()
		}
	}
	pick(&mf.Encoder, "encoder-")
	pick(&mf.Decoder, "decoder-")
	pick(&mf.Joiner, "joiner-")
	if mf.Tokens == "" || mf.Encoder == "" || mf.Decoder == "" || mf.Joiner == "" {
		return manifest{}, fmt.Errorf("sherpaasr: model dir %s incomplete: %+v", dir, mf)
	}
	return mf, nil
}

// sortOnnx puts non-int8 (fp32) entries first, then prefers non-.int8 names
// lexicographically for determinism.
func sortOnnx(names []string) {
	for i := 1; i < len(names); i++ {
		for j := i; j > 0; j-- {
			a, b := names[j-1], names[j]
			aInt8 := strings.Contains(a, "int8")
			bInt8 := strings.Contains(b, "int8")
			if bInt8 != aInt8 && bInt8 && !aInt8 {
				names[j-1], names[j] = b, a
				continue
			}
			if aInt8 == bInt8 && a > b {
				names[j-1], names[j] = b, a
			}
		}
	}
}

func releaseURL(asset string) string { return releaseBase + "/" + asset }

func isLibFile(name string) bool {
	for _, ext := range []string{".dylib", ".so", ".dll"} {
		if strings.HasSuffix(strings.ToLower(name), ext) ||
			strings.Contains(strings.ToLower(name), ext+".") {
			return true
		}
	}
	return false
}

// fetchArchive downloads one .tar.bz2 through the mirror list, streams it
// through a temp file, and extracts accepted entries into targetDir.
// complete(base) is an optional post-extract check (nil to skip); when it
// fails the error names what is missing.
func fetchArchive(ctx context.Context, url, targetDir string, accept func(name string) bool,
	destFor func(name string) string, complete func(base string) bool, onProgress ProgressFn) error {

	client := &http.Client{Timeout: 0}
	var lastErr error
	for _, prefix := range archiveMirrors {
		if err := fetchOnce(ctx, client, prefix+url, accept, destFor, onProgress); err == nil {
			if complete != nil {
				found := false
				_ = filepath.Walk(targetDir, func(p string, fi os.FileInfo, err error) error {
					if err == nil && !fi.IsDir() && complete(fi.Name()) {
						found = true
					}
					return nil
				})
				if !found {
					lastErr = fmt.Errorf("archive did not contain the expected library")
					continue
				}
			}
			return nil
		} else {
			lastErr = err
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	return fmt.Errorf("all sherpa-onnx sources failed for %s, last error: %w", url, lastErr)
}

func fetchOnce(ctx context.Context, client *http.Client, url string,
	accept func(name string) bool, destFor func(name string) string, onProgress ProgressFn) error {

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", dlUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	total := resp.ContentLength
	var downloaded int64
	count := func(n int64) {
		downloaded += n
		if onProgress != nil {
			onProgress(downloaded, maxI64(total, 0))
		}
	}

	// Stream to a temp file first: bzip2 is single-pass, and a failed
	// download must not leave partial extracts behind.
	tmp, err := os.CreateTemp("", "sherpa-dl-*.tar.bz2")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	size, err := io.CopyBuffer(tmp, resp.Body, make([]byte, 256<<10))
	tmp.Close()
	if err != nil {
		return err
	}
	count(size)

	f, err := os.Open(tmp.Name())
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(bzip2.NewReader(f))
	extracted := 0
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if hdr.Typeflag == tar.TypeSymlink || hdr.Typeflag == tar.TypeLink || !accept(hdr.Name) {
			continue
		}
		out, err := os.Create(destFor(hdr.Name))
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(out, tr)
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
		// Shared libraries need the exec bit on unix.
		if isLibFile(hdr.Name) {
			_ = os.Chmod(destFor(hdr.Name), 0o755)
		}
		extracted++
	}
	if extracted == 0 {
		return fmt.Errorf("archive %s had no matching entries", url)
	}
	return nil
}

func maxI64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
