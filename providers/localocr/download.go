// Download bootstrap for localocr: fetches the ONNX Runtime shared library
// (shared download logic with localonnx) and the PP-OCRv4 det/rec weights
// plus the charset file into the localocr cache layout.
//
// Sources:
//   - weights: Hugging Face mirror SWHL/RapidOCR (official endpoint first,
//     hf-mirror.com as fallback — the same endpoint strategy as localonnx)
//   - charset: ppocr_keys_v1.txt from the PaddleOCR repository (raw GitHub,
//     with public proxy mirrors; the file is 6623 single-char lines which
//     matches LoadCharset's blank-first + trailing-space class convention)
package localocr

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/odysseythink/pantheon/providers/localonnx"
)

// Sources, overridable for tests and private deployments.
var (
	ocrHFEndpoints = []string{"https://huggingface.co", "https://hf-mirror.com"}
	ocrHFRepo      = "SWHL/RapidOCR"
	ocrHFDir       = "PP-OCRv4"

	keysURLs = []string{
		"https://raw.githubusercontent.com/PaddlePaddle/PaddleOCR/main/ppocr/utils/ppocr_keys_v1.txt",
		"https://gh-proxy.com/https://raw.githubusercontent.com/PaddlePaddle/PaddleOCR/main/ppocr/utils/ppocr_keys_v1.txt",
		"https://ghproxy.net/https://raw.githubusercontent.com/PaddlePaddle/PaddleOCR/main/ppocr/utils/ppocr_keys_v1.txt",
	}
)

// DownloadModels ensures the ORT runtime library and both PP-OCRv4 models
// (weights + dict.txt) are on disk. Already-present artifacts are skipped,
// so the call is idempotent and safe to poll from a UI.
func DownloadModels(ctx context.Context, root string, onProgress localonnx.ProgressFn) error {
	if !DepsAvailable(root) {
		// Reuse localonnx's runtime fetch (official MS release + CN proxies),
		// then mirror the library into the OCR cache dir so both modules can
		// be wired independently.
		if err := localonnx.DownloadRuntime(ctx, root, onProgress); err != nil {
			return fmt.Errorf("onnxruntime: %w", err)
		}
		if err := copyRuntimeLib(root); err != nil {
			return fmt.Errorf("mirror onnxruntime lib: %w", err)
		}
	}
	for _, m := range []Model{DetModel, RecModel} {
		if IsModelDownloaded(root, m) {
			continue
		}
		if err := os.MkdirAll(modelDir(root, m), 0o755); err != nil {
			return err
		}
		for _, f := range m.Files {
			dest := filepath.Join(modelDir(root, m), f)
			if f == "dict.txt" {
				// charset: local file name differs from the upstream name
				if err := fetchFirst(ctx, keysURLs, dest, onProgress); err != nil {
					return fmt.Errorf("dict.txt: %w", err)
				}
				continue
			}
			urls := make([]string, 0, len(ocrHFEndpoints))
			for _, ep := range ocrHFEndpoints {
				urls = append(urls, ep+"/"+ocrHFRepo+"/resolve/main/"+ocrHFDir+"/"+f)
			}
			if err := fetchFirst(ctx, urls, dest, onProgress); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
		}
	}
	return nil
}

// copyRuntimeLib mirrors the freshly downloaded ORT library from the
// localonnx cache dir into the OCR cache dir (same file name convention).
func copyRuntimeLib(root string) error {
	src := filepath.Join(localonnx.RuntimeDir(root), RuntimeLibName())
	dst := RuntimeLibPath(root)
	if src == dst {
		return nil
	}
	if _, err := os.Stat(src); err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	return out.Close()
}

// fetchFirst tries each URL in order; the file lands atomically via .part.
func fetchFirst(ctx context.Context, urls []string, dest string, onProgress localonnx.ProgressFn) error {
	if _, err := os.Stat(dest); err == nil {
		return nil
	}
	client := &http.Client{Timeout: 0}
	var lastErr error
	for _, url := range urls {
		if err := downloadTo(ctx, client, url, dest, onProgress); err == nil {
			return nil
		} else {
			lastErr = err
			if ctx.Err() != nil {
				return ctx.Err()
			}
		}
	}
	return fmt.Errorf("all sources failed, last error: %w", lastErr)
}

func downloadTo(ctx context.Context, client *http.Client, url, dest string, onProgress localonnx.ProgressFn) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "pantheon-localocr-download")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	total := resp.ContentLength
	var downloaded int64
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				f.Close()
				os.Remove(tmp)
				return werr
			}
			downloaded += int64(n)
			if onProgress != nil {
				onProgress(downloaded, maxI64(total, 0))
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			f.Close()
			os.Remove(tmp)
			return rerr
		}
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func maxI64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
