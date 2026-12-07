// Package sherpaasr provides streaming (online) ASR on top of sherpa-onnx's
// C API, with no CGO: every entry point is bound via purego Dlsym against the
// sherpa-onnx shared library (unlike ONNX Runtime's function table, the
// sherpa-onnx C API exports independent symbols, so name-based lookup works).
//
// Layout mirrors providers/localocr: the shared library is expected under
// LibDir(root), fetched by the model/library downloader; e2e paths are gated
// on the library being present.
//
// C API surface used (sherpa-onnx >= 1.10, c-api.h):
//
//	const SherpaOnnxOnlineRecognizer *SherpaOnnxCreateOnlineRecognizer(const SherpaOnnxOnlineRecognizerConfig *)
//	void  SherpaOnnxDestroyOnlineRecognizer(const SherpaOnnxOnlineRecognizer *)
//	const SherpaOnnxOnlineStream *SherpaOnnxCreateOnlineStream(const SherpaOnnxOnlineRecognizer *)
//	void  SherpaOnnxOnlineStreamAcceptWaveform(const SherpaOnnxOnlineStream *, int sample_rate, const float *, int n)
//	int   SherpaOnnxIsOnlineStreamReady(const SherpaOnnxOnlineRecognizer *, const SherpaOnnxOnlineStream *)
//	void  SherpaOnnxDecodeOnlineStream(const SherpaOnnxOnlineRecognizer *, const SherpaOnnxOnlineStream *)
//	int   SherpaOnnxOnlineStreamIsEndpoint(const SherpaOnnxOnlineRecognizer *, const SherpaOnnxOnlineStream *)
//	const SherpaOnnxOnlineRecognizerResult *SherpaOnnxGetOnlineStreamResult(const SherpaOnnxOnlineRecognizer *, const SherpaOnnxOnlineStream *)
//	const char *SherpaOnnxGetOnlineStreamResultAsJson(...)  // alternative
//	const char *SherpaOnnxOnlineRecognizerResultText(const SherpaOnnxOnlineRecognizerResult *)
//	void  SherpaOnnxDestroyOnlineRecognizerResult(...)
//	void  SherpaOnnxResetOnlineStream(...)
//	void  SherpaOnnxDestroyOnlineStream(...)
//
// NOTE (v0): the recognizer config struct marshaling is deliberately stubbed
// behind configBytes() — the exact C struct layout must be copied from the
// sherpa-onnx version shipping with the target runtime before first real
// dial. The symbol layer below is final; only configBytes is version-bound.
package sherpaasr

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"
)

// LibDir returns the cache root for the ASR library + models.
func LibDir(root string) string { return filepath.Join(root, "asr") }

// LibName is the platform-specific sherpa-onnx shared library name.
func LibName() string {
	switch runtime.GOOS {
	case "windows":
		return "sherpa-onnx.dll"
	case "darwin":
		return "libsherpa-onnx.dylib"
	default:
		return "libsherpa-onnx.so"
	}
}

// LibPath is where the shared library is expected.
func LibPath(root string) string { return filepath.Join(LibDir(root), LibName()) }

// DepsAvailable reports whether the sherpa-onnx library file exists.
func DepsAvailable(root string) bool {
	_, err := os.Stat(LibPath(root))
	return err == nil
}

// RecognizerConfig is the Go-facing configuration for streaming recognition.
type RecognizerConfig struct {
	TokensFile              string // tokens.txt path
	EncoderFile             string // streaming zipformer encoder ONNX
	DecoderFile             string
	JoinerFile              string
	NumThreads              int
	SampleRate              int     // 16000
	DecodingMethod          string  // "modified_beam_search" | "greedy_search"
	Rule1MinTrailingSilence float64 // endpoint rule 1 (2.4 recommended)
	Rule2MinTrailingSilence float64 // endpoint rule 2 (1.2 recommended)
	Rule3MinUtteranceLength float64 // endpoint rule 3 (20 recommended)
}

// Result is one decoded utterance snapshot.
type Result struct {
	Text       string
	Timestamps []int32 // token timestamps when available
}

// StreamingRecognizer wraps one recognizer + one active stream.
type StreamingRecognizer struct {
	recognizer uintptr
	stream     uintptr
	symbols    *symbolTable
}

// NewStreamingRecognizer loads the library and opens a streaming session.
// v0: returns ErrConfigLayoutPending until configBytes is implemented
// against the shipped sherpa-onnx version (see package doc).
func NewStreamingRecognizer(root string, cfg RecognizerConfig) (*StreamingRecognizer, error) {
	syms, err := loadSymbols(LibPath(root))
	if err != nil {
		return nil, err
	}
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	blob := configBytes(cfg)
	if blob == nil {
		return nil, ErrConfigLayoutPending
	}
	fn := syms.must("SherpaOnnxCreateOnlineRecognizer")
	rec := callPtr(fn, uintptr(unsafe.Pointer(unsafe.SliceData(blob))))
	if rec == 0 {
		return nil, errors.New("sherpaasr: create recognizer failed (check model paths / tokens)")
	}
	stream := callPtr(syms.must("SherpaOnnxCreateOnlineStream"), rec)
	return &StreamingRecognizer{recognizer: rec, stream: stream, symbols: &syms}, nil
}

// ErrConfigLayoutPending is returned until the C config struct layout is
// pinned to the shipped sherpa-onnx version.
var ErrConfigLayoutPending = errors.New("sherpaasr: config struct layout pending (pin c-api.h version first)")

// AcceptWaveform feeds 16 kHz mono PCM samples into the stream.
func (s *StreamingRecognizer) AcceptWaveform(samples []float32) {
	fn := s.symbols.must("SherpaOnnxOnlineStreamAcceptWaveform")
	callVoid(fn, s.recognizer, s.stream, uintptr(floatPtr(samples)), uintptr(len(samples)))
	_ = fn
}

// IsReady reports whether the feature pipeline has a decodable chunk.
func (s *StreamingRecognizer) IsReady() bool {
	fn := s.symbols.must("SherpaOnnxIsOnlineStreamReady")
	return callInt(fn, s.recognizer, s.stream) != 0
}

// Decode runs one incremental decode step (call while IsReady).
func (s *StreamingRecognizer) Decode() {
	fn := s.symbols.must("SherpaOnnxDecodeOnlineStream")
	callVoid(fn, s.recognizer, s.stream)
}

// IsEndpoint reports whether an utterance boundary was reached (per the
// configured rules); after Reset the next decode starts a fresh utterance.
func (s *StreamingRecognizer) IsEndpoint() bool {
	fn := s.symbols.must("SherpaOnnxOnlineStreamIsEndpoint")
	return callInt(fn, s.recognizer, s.stream) != 0
}

// Result returns the current partial/final text.
func (s *StreamingRecognizer) Result() Result {
	fn := s.symbols.must("SherpaOnnxGetOnlineStreamResult")
	res := callPtr(fn, s.recognizer, s.stream)
	if res == 0 {
		return Result{}
	}
	defer callVoid(s.symbols.must("SherpaOnnxDestroyOnlineRecognizerResult"), res)
	textFn := s.symbols.must("SherpaOnnxOnlineRecognizerResultText")
	return Result{Text: cStringAt(callPtr(textFn, res))}
}

// Reset clears the stream state after an endpoint (keeps the stream alive).
func (s *StreamingRecognizer) Reset() {
	callVoid(s.symbols.must("SherpaOnnxResetOnlineStream"), s.recognizer, s.stream)
}

// Close destroys the stream and recognizer.
func (s *StreamingRecognizer) Close() {
	if s.stream != 0 {
		callVoid(s.symbols.must("SherpaOnnxDestroyOnlineStream"), s.stream)
		s.stream = 0
	}
	if s.recognizer != 0 {
		callVoid(s.symbols.must("SherpaOnnxDestroyOnlineRecognizer"), s.recognizer)
		s.recognizer = 0
	}
}

func validateConfig(cfg RecognizerConfig) error {
	if cfg.TokensFile == "" {
		return errors.New("sherpaasr: TokensFile is required")
	}
	if cfg.EncoderFile == "" || cfg.DecoderFile == "" || cfg.JoinerFile == "" {
		return errors.New("sherpaasr: streaming zipformer model files are required")
	}
	if cfg.SampleRate == 0 {
		cfg.SampleRate = 16000
	}
	return nil
}
