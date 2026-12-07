// Package localocr runs PaddleOCR-style ONNX models locally (text detection
// + recognition) with no CGO: inference goes through providers/ortcore, image
// preprocessing and CTC decoding are pure Go.
//
// Pipeline (ports the RapidOCR / PaddleOCR-ONNX flow):
//
//	image → letterbox(det) → DBNet prob map → text boxes
//	      → per-box crop → letterbox(rec) → CRNN logits → CTC decode
//
// Models follow the PP-OCRv3/v4 ONNX exports used by RapidOCR; weights are
// fetched from the configured mirrors the same way localonnx fetches
// embedding models. E2E runs are gated on the weights being present.
package localocr

import (
	"fmt"
	"hash/fnv"
	"path/filepath"
	"runtime"
)

// Role distinguishes the two stages of the pipeline.
type Role string

const (
	RoleDet Role = "det" // DBNet text detection
	RoleRec Role = "rec" // CRNN/SVTR text recognition
)

// Model is one catalog entry.
type Model struct {
	ID       string // stable cache key
	Role     Role
	Files    []string // required files (onnx weights first, dict last for rec)
	SizeMB   int      // approximate download size
	Source   string   // direct download URL (COS or GitHub release)
	AltURL   string   // fallback mirror
	Revision string   // pinned source revision, informational
}

// RuntimeDir returns the cache root used by the local OCR modules
// (pantheon local models dir, shared layout with localonnx).
func RuntimeDir(root string) string { return filepath.Join(root, "ocr") }

// RuntimeLibName is the expected ONNX Runtime shared library name.
func RuntimeLibName() string {
	switch runtime.GOOS {
	case "windows":
		return "onnxruntime.dll"
	case "darwin":
		return "libonnxruntime.dylib"
	default:
		return "libonnxruntime.so"
	}
}

// RuntimeLibPath is where the ORT library is expected (same dir as localonnx
// so one download serves every local inference module).
func RuntimeLibPath(root string) string {
	return filepath.Join(RuntimeDir(root), RuntimeLibName())
}

// DetModel is the PP-OCRv4 detection head (DBNet, output: prob map fp32).
var DetModel = Model{
	ID:       "paddle/ch_PP-OCRv4_det",
	Role:     RoleDet,
	Files:    []string{"ch_PP-OCRv4_det_infer.onnx"},
	SizeMB:   5,
	Revision: "RapidOCR v2 model zoo",
}

// RecModel is the PP-OCRv4 recognition head (CRNN/SVTR, CTC output).
// dict.txt is the charset file (ppocr_keys_v1 + space appended at decode).
var RecModel = Model{
	ID:       "paddle/ch_PP-OCRv4_rec",
	Role:     RoleRec,
	Files:    []string{"ch_PP-OCRv4_rec_infer.onnx", "dict.txt"},
	SizeMB:   11,
	Revision: "RapidOCR v2 model zoo",
}

// Find locates a catalog entry by id.
func Find(id string) (Model, bool) {
	switch id {
	case DetModel.ID:
		return DetModel, true
	case RecModel.ID:
		return RecModel, true
	}
	return Model{}, false
}

// Fingerprint is a cheap content hash used by cache validity checks.
func Fingerprint(m Model) string {
	h := fnv.New64a()
	_, _ = fmt.Fprintf(h, "%s|%s|%d", m.ID, m.Revision, len(m.Files))
	return fmt.Sprintf("%016x", h.Sum64())
}
