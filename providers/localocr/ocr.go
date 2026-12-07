package localocr

import (
	"bytes"
	"encoding/binary"
	"fmt"
	ortcore "github.com/odysseythink/pantheon/providers/ortcore"
	"image"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"unsafe"
)

// detInputSide bounds the det input: letterbox to a long edge of 960 and pad
// to multiples of 32 (PaddleOCR det convention).
const (
	detMaxSide  = 960
	detStride   = 32
	detThresh   = 0.3 // DBNet binarization threshold
	recHeight   = 48  // PP-OCRv4 rec line height
	recMaxWidth = 3200
)

// sessionBundle mirrors localonnx: one loaded model per catalog id.
type sessionBundle struct {
	mu       sync.Mutex
	model    Model
	onnx     []byte
	session  *ortcore.Session
	inNames  []string
	outNames []string
}

var (
	initOnce sync.Once
	initErr  error
	sessMu   sync.Mutex
	sessions = map[string]*sessionBundle{}
	runGate  sync.Mutex // serializes inference on the shared OrtEnv
)

// DepsAvailable reports whether the ORT library file exists.
func DepsAvailable(root string) bool {
	_, err := os.Stat(RuntimeLibPath(root))
	return err == nil
}

// IsModelDownloaded reports whether every file of a model exists.
func IsModelDownloaded(root string, m Model) bool {
	dir := modelDir(root, m)
	for _, f := range m.Files {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			return false
		}
	}
	return true
}

func modelDir(root string, m Model) string { return filepath.Join(RuntimeDir(root), m.ID) }

func ensureRuntime(root string) error {
	lib := RuntimeLibPath(root)
	if _, err := os.Stat(lib); err != nil {
		return fmt.Errorf("onnxruntime library not found at %s (download any local model to fetch it)", lib)
	}
	initOnce.Do(func() { initErr = ortcore.Initialize(lib) })
	if initErr != nil {
		return fmt.Errorf("initialize onnxruntime: %w", initErr)
	}
	return nil
}

func getSession(root string, m Model) (*sessionBundle, error) {
	sessMu.Lock()
	defer sessMu.Unlock()
	if s, ok := sessions[m.ID]; ok {
		return s, nil
	}
	if err := ensureRuntime(root); err != nil {
		return nil, err
	}
	dir := modelDir(root, m)
	onnxPath := filepath.Join(dir, m.Files[0])
	model, err := os.ReadFile(onnxPath)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", onnxPath, err)
	}
	session, err := ortcore.NewSession(model)
	if err != nil {
		return nil, err
	}
	s := &sessionBundle{model: m, onnx: model, session: session}
	sessions[m.ID] = s
	return s, nil
}

// CloseAll releases every cached session (shutdown paths).
func CloseAll() {
	sessMu.Lock()
	defer sessMu.Unlock()
	for id, s := range sessions {
		s.session.Destroy()
		delete(sessions, id)
	}
}

// TextRegion is one recognized text line.
type TextRegion struct {
	Box   image.Rectangle
	Text  string
	Score float32
}

// RecognizeImage runs the full det→rec pipeline over an image (PNG/JPEG).
// Requires both models downloaded; returns regions in reading order.
func RecognizeImage(root string, imageBytes []byte) ([]TextRegion, error) {
	src, err := decodeImage(imageBytes)
	if err != nil {
		return nil, err
	}
	if err := ensureRuntime(root); err != nil {
		return nil, err
	}
	detS, err := getSession(root, DetModel)
	if err != nil {
		return nil, fmt.Errorf("det model: %w", err)
	}
	recS, err := getSession(root, RecModel)
	if err != nil {
		return nil, fmt.Errorf("rec model: %w", err)
	}
	charset, err := loadRecCharset(root)
	if err != nil {
		return nil, err
	}

	// ---- det: letterbox → run → prob map → boxes ----
	plane, scale, _, _ := letterbox(src, detMaxSide, detStride)
	prob, pw, ph, err := runDet(detS, plane)
	if err != nil {
		return nil, fmt.Errorf("det: %w", err)
	}
	boxes := dbnetPostProcess(prob, pw, ph, scale, detThresh)

	// ---- rec: crop each box → line tensor → CTC ----
	runGate.Lock()
	defer runGate.Unlock()
	regions := make([]TextRegion, 0, len(boxes))
	for _, box := range boxes {
		crop, ok := cropPlane(plane, box.Rect.Min.X, box.Rect.Min.Y,
			box.Rect.Dx(), box.Rect.Dy())
		if !ok {
			continue
		}
		line := resizePlaneHeight(crop, recHeight, recMaxWidth)
		// rec 输入是 NHWC（PaddleOCR rec 导出为 channels-last）
		text, score, err := runRec(recS, charset, line)
		if err != nil {
			return nil, fmt.Errorf("rec: %w", err)
		}
		if text == "" {
			continue
		}
		regions = append(regions, TextRegion{Box: box.Rect, Text: text, Score: score * box.Score})
	}
	return regions, nil
}

// loadRecCharset reads dict.txt next to the rec weights.
func loadRecCharset(root string) (*Charset, error) {
	raw, err := os.ReadFile(filepath.Join(modelDir(root, RecModel), "dict.txt"))
	if err != nil {
		return nil, fmt.Errorf("read dict.txt: %w", err)
	}
	return LoadCharset(string(raw)), nil
}

// runDet executes the DBNet graph: input (1,3,H,W) fp32 → output prob map.
func runDet(s *sessionBundle, plane Plane) ([]float32, int, int, error) {
	n := plane.H * plane.W
	input := make([]float32, 3*n) // 图像已归一化到 [0,1]；DBNet ONNX 导出内置 mean/scale
	copy(input, plane.Data)
	shape := []int64{1, 3, int64(plane.H), int64(plane.W)}

	t, err := ortcore.MakeTensor(unsafe.Pointer(unsafe.SliceData(input)), len(input)*4, ortcore.TypeFloat32, shape)
	if err != nil {
		return nil, 0, 0, err
	}
	defer t.Release()
	runtime.KeepAlive(input)

	outputs := []unsafe.Pointer{nil}
	inNames, outNames, err := graphIONames(s)
	if err != nil {
		return nil, 0, 0, err
	}
	if err := ortcore.Run(s.session, inNames, outNames, []ortcore.Tensor{t}, outputs); err != nil {
		return nil, 0, 0, err
	}
	info, err := ortcore.TensorInfoOf(outputs[0])
	if err != nil {
		return nil, 0, 0, err
	}
	elemCount := 1
	for _, d := range info.Shape {
		elemCount *= int(d)
	}
	data, err := ortcore.TensorData(outputs[0], elemCount)
	if err != nil {
		return nil, 0, 0, err
	}
	// 输出可能是 (1,1,H,W) 或 (1,H,W)
	switch len(info.Shape) {
	case 4:
		return data, int(info.Shape[3]), int(info.Shape[2]), nil
	case 3:
		return data, int(info.Shape[2]), int(info.Shape[1]), nil
	default:
		return nil, 0, 0, fmt.Errorf("det 输出秩 %d 不受支持", len(info.Shape))
	}
}

// runRec executes the CRNN/SVTR graph: input (1,3,H,W) NCHW fp32 → CTC
// logits (seq, classes)。输入按 PaddleOCR rec 惯例归一化到 [-1,1]。
// （v4 ONNX 导出的输入轴序是 NCHW，与早期 RapidOCR NHWC 导出不同——e2e 验证。）
func runRec(s *sessionBundle, charset *Charset, line Plane) (string, float32, error) {
	hw := line.H * line.W
	input := make([]float32, 3*hw)
	for c := 0; c < 3; c++ {
		base := c * hw
		for i := 0; i < hw; i++ {
			input[base+i] = line.Data[base+i]*2 - 1
		}
	}
	shape := []int64{1, 3, int64(line.H), int64(line.W)}

	t, err := ortcore.MakeTensor(unsafe.Pointer(unsafe.SliceData(input)), len(input)*4, ortcore.TypeFloat32, shape)
	if err != nil {
		return "", 0, err
	}
	defer t.Release()
	runtime.KeepAlive(input)

	outputs := []unsafe.Pointer{nil}
	inNames, outNames, err := graphIONames(s)
	if err != nil {
		return "", 0, err
	}
	if err := ortcore.Run(s.session, inNames, outNames, []ortcore.Tensor{t}, outputs); err != nil {
		return "", 0, err
	}
	info, err := ortcore.TensorInfoOf(outputs[0])
	if err != nil {
		return "", 0, err
	}
	elemCount := 1
	for _, d := range info.Shape {
		elemCount *= int(d)
	}
	logits, err := ortcore.TensorData(outputs[0], elemCount)
	if err != nil {
		return "", 0, err
	}
	// (1, seq, classes) 或 (seq, classes)；classes 取 charset 长度兜底
	seq := elemCount / max(1, len(charset.Glyphs))
	classes := len(charset.Glyphs)
	if len(info.Shape) >= 2 {
		seq = int(info.Shape[len(info.Shape)-2])
		classes = int(info.Shape[len(info.Shape)-1])
	}
	if seq <= 0 || classes <= 1 {
		return "", 0, fmt.Errorf("rec 输出形状异常 %v", info.Shape)
	}
	res := charset.CTCGreedy(logits, seq, classes)
	return res.Text, res.Score, nil
}

// graphIONames inspects input/output names (cached per session). PP-OCR
// graphs have exactly one input and one output; using runtime introspection
// instead of hard-coded export names keeps us version-proof.
func graphIONames(s *sessionBundle) ([]string, []string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.inNames == nil {
		in, out, err := ortcore.IONames(s.session)
		if err != nil {
			return nil, nil, err
		}
		if len(in) != 1 || len(out) != 1 {
			return nil, nil, fmt.Errorf("OCR %s 图形 IO 形状异常: %d 入 / %d 出", s.model.ID, len(in), len(out))
		}
		s.inNames, s.outNames = in, out
	}
	return s.inNames, s.outNames, nil
}

// unused: binary import reserved for future ONNX graph parsing (v1 removes
// the hard-coded graph IO names above).
var _ = binary.LittleEndian
var _ = math.MaxFloat32
var _ = bytes.MinRead
