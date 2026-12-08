// Package sherpaasr provides streaming (online) ASR on top of sherpa-onnx's
// C API, with no CGO: every entry point is bound via purego Dlsym against the
// sherpa-onnx shared library (unlike ONNX Runtime's function table, the
// sherpa-onnx C API exports independent symbols, so name-based lookup works).
//
// Layout mirrors providers/localocr: the shared library is expected under
// LibDir(root), fetched by the model/library downloader; e2e paths are gated
// on the library being present.
//
// VERSION PIN: the recognizer config struct is marshaled against
// sherpa-onnx v1.10.30 (sherpa-onnx/c-api/c-api.h). Any library upgrade must
// re-verify the struct layout — see cOnlineRecognizerConfig and the offset
// assertions in sherpaasr_test.go.
//
// C API surface used (sherpa-onnx v1.10.30):
//
//	const SherpaOnnxOnlineRecognizer *SherpaOnnxCreateOnlineRecognizer(const SherpaOnnxOnlineRecognizerConfig *)
//	void  SherpaOnnxDestroyOnlineRecognizer(const SherpaOnnxOnlineRecognizer *)
//	const SherpaOnnxOnlineStream *SherpaOnnxCreateOnlineStream(const SherpaOnnxOnlineRecognizer *)
//	void  SherpaOnnxOnlineStreamAcceptWaveform(const SherpaOnnxOnlineStream *, int32_t sample_rate, const float *, int32_t n)
//	int   SherpaOnnxIsOnlineStreamReady(const SherpaOnnxOnlineRecognizer *, const SherpaOnnxOnlineStream *)
//	void  SherpaOnnxDecodeOnlineStream(const SherpaOnnxOnlineRecognizer *, const SherpaOnnxOnlineStream *)
//	int   SherpaOnnxOnlineStreamIsEndpoint(const SherpaOnnxOnlineRecognizer *, const SherpaOnnxOnlineStream *)
//	const SherpaOnnxOnlineRecognizerResult *SherpaOnnxGetOnlineStreamResult(...)
//	void  SherpaOnnxDestroyOnlineRecognizerResult(...)
//	void  SherpaOnnxResetOnlineStream(...)
//	void  SherpaOnnxDestroyOnlineStream(...)
package sherpaasr

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"unsafe"
)

// LibDir returns the cache root for the ASR library + models.
func LibDir(root string) string { return filepath.Join(root, "asr") }

// LibName is the platform-specific sherpa-onnx C API shared library name.
// (The release archives split the C API into libsherpa-onnx-c-api.*, which
// depends on libcargs.* and libonnxruntime.* in the same directory; the
// loader preloads those in order before opening the C API library.)
func LibName() string {
	switch runtime.GOOS {
	case "windows":
		return "sherpa-onnx-c-api.dll"
	case "darwin":
		return "libsherpa-onnx-c-api.dylib"
	default:
		return "libsherpa-onnx-c-api.so"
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
	NumThreads              int     // default 1
	SampleRate              int     // default 16000
	DecodingMethod          string  // default "modified_beam_search"
	Rule1MinTrailingSilence float32 // endpoint rule 1 (2.4 recommended)
	Rule2MinTrailingSilence float32 // endpoint rule 2 (1.2 recommended)
	Rule3MinUtteranceLength float32 // endpoint rule 3 (20 recommended)
}

// Result is one decoded utterance snapshot.
type Result struct {
	Text       string
	Timestamps []float32 // per-token timestamps in seconds (nil when unavailable)
}

// StreamingRecognizer wraps one recognizer + one active stream.
type StreamingRecognizer struct {
	recognizer uintptr
	stream     uintptr
	sampleRate int32
	symbols    *symbolTable
}

// NewStreamingRecognizer loads the library and opens a streaming session.
func NewStreamingRecognizer(root string, cfg RecognizerConfig) (*StreamingRecognizer, error) {
	syms, err := loadSymbols(LibPath(root))
	if err != nil {
		return nil, err
	}
	if err := validateConfig(&cfg); err != nil {
		return nil, err
	}
	ccfg := buildCConfig(cfg)
	fn := syms.must("SherpaOnnxCreateOnlineRecognizer")
	rec := callPtr(fn, uintptr(unsafe.Pointer(ccfg)))
	runtime.KeepAlive(ccfg)
	if rec == 0 {
		return nil, fmt.Errorf("sherpaasr: create recognizer failed (check model paths / tokens)")
	}
	stream := callPtr(syms.must("SherpaOnnxCreateOnlineStream"), rec)
	if stream == 0 {
		callVoid(syms.must("SherpaOnnxDestroyOnlineRecognizer"), rec)
		return nil, fmt.Errorf("sherpaasr: create stream failed")
	}
	return &StreamingRecognizer{recognizer: rec, stream: stream, sampleRate: int32(cfg.SampleRate), symbols: &syms}, nil
}

// ptrOf reinterprets a C-returned uintptr as a pointer (same trick as
// ortcore.PtrOf: converting via the address avoids vet's unsafeptr flag).
func ptrOf(r uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&r))
}

// AcceptWaveform feeds mono PCM samples into the stream (C signature:
// AcceptWaveform(stream, sample_rate, samples, n) — note the stream comes
// first, unlike the recognizer-taking functions).
func (s *StreamingRecognizer) AcceptWaveform(samples []float32) {
	fn := s.symbols.must("SherpaOnnxOnlineStreamAcceptWaveform")
	callVoid(fn, s.stream, uintptr(s.sampleRate),
		uintptr(unsafe.Pointer(unsafe.SliceData(samples))), uintptr(len(samples)))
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
	// v1.10.30 SherpaOnnxOnlineRecognizerResult layout (see offset test):
	// text *char @0, tokens *char @8, tokens_arr @16, timestamps *float @24,
	// count int32 @32, json *char @40.
	base := ptrOf(res)
	text := cStringAt(*(*uintptr)(base))
	tsPtr := *(*uintptr)(unsafe.Add(base, 24))
	count := *(*int32)(unsafe.Add(base, 32))
	var ts []float32
	if tsPtr != 0 && count > 0 {
		ts = append(ts, unsafe.Slice((*float32)(ptrOf(tsPtr)), count)...)
	}
	return Result{Text: text, Timestamps: ts}
}

// Reset clears the stream state after an endpoint (keeps the stream alive).
func (s *StreamingRecognizer) Reset() {
	// v1.10.30 导出符号为 SherpaOnnxOnlineStreamReset（旧名 SherpaOnnxResetOnlineStream
	// 不存在，must() 会 panic）；C 签名双参 (recognizer, stream)，与 Decode 同形
	callVoid(s.symbols.must("SherpaOnnxOnlineStreamReset"), s.recognizer, s.stream)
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

// validateConfig checks required paths and applies defaults in place.
func validateConfig(cfg *RecognizerConfig) error {
	if cfg.TokensFile == "" {
		return fmt.Errorf("sherpaasr: TokensFile is required")
	}
	if cfg.EncoderFile == "" || cfg.DecoderFile == "" || cfg.JoinerFile == "" {
		return fmt.Errorf("sherpaasr: streaming zipformer model files are required")
	}
	if cfg.SampleRate == 0 {
		cfg.SampleRate = 16000
	}
	if cfg.NumThreads == 0 {
		cfg.NumThreads = 1
	}
	if cfg.DecodingMethod == "" {
		cfg.DecodingMethod = "modified_beam_search"
	}
	return nil
}

// ---------------------------------------------------------------------------
// v1.10.30 C struct marshaling (64-bit little-endian: char* 8B align 8,
// int32/float32 4B). Field order copied verbatim from c-api.h v1.10.30;
// Go's natural alignment matches C for these primitive types on 64-bit.
// ---------------------------------------------------------------------------

// cOnlineRecognizerConfig mirrors SherpaOnnxOnlineRecognizerConfig v1.10.30.
type cOnlineRecognizerConfig struct {
	// SherpaOnnxFeatureConfig feat_config
	sampleRate int32
	featureDim int32

	// SherpaOnnxOnlineModelConfig model_config
	//   SherpaOnnxOnlineTransducerModelConfig transducer
	encoder *byte
	decoder *byte
	joiner  *byte
	//   SherpaOnnxOnlineParaformerModelConfig paraformer
	pfEncoder *byte
	pfDecoder *byte
	//   SherpaOnnxOnlineZipformer2CtcModelConfig zipformer2_ctc
	zipCtcModel *byte
	tokens      *byte
	numThreads  int32
	provider    *byte
	debug       int32
	modelType   *byte
	modelingUnit *byte
	bpeVocab    *byte
	tokensBuf   *byte
	tokensBufSize int32

	decodingMethod *byte
	maxActivePaths int32
	enableEndpoint int32
	rule1          float32
	rule2          float32
	rule3          float32
	hotwordsFile   *byte
	hotwordsScore  float32

	// SherpaOnnxOnlineCtcFstDecoderConfig ctc_fst_decoder_config
	cfdGraph     *byte
	cfdMaxActive int32

	ruleFsts        *byte
	ruleFars        *byte
	blankPenalty    float32
	hotwordsBuf     *byte
	hotwordsBufSize int32
}

// cstr allocates a NUL-terminated copy; the returned pointer keeps the
// backing array alive via GC while the config struct references it.
func cstr(s string) *byte {
	b := make([]byte, len(s)+1)
	copy(b, s)
	return &b[0]
}

// buildCConfig fills the pinned C struct. sherpa-onnx copies all strings
// into C++ structures during SherpaOnnxCreateOnlineRecognizer, so Go-owned
// memory is safe to release once that call returns (enforced via
// runtime.KeepAlive at the call site).
func buildCConfig(cfg RecognizerConfig) *cOnlineRecognizerConfig {
	return &cOnlineRecognizerConfig{
		sampleRate: int32(cfg.SampleRate),
		featureDim: 80, // fbank dim of all shipped streaming zipformer models
		encoder:    cstr(cfg.EncoderFile),
		decoder:    cstr(cfg.DecoderFile),
		joiner:     cstr(cfg.JoinerFile),
		tokens:     cstr(cfg.TokensFile),
		numThreads: int32(cfg.NumThreads),
		decodingMethod: cstr(cfg.DecodingMethod),
		maxActivePaths: 4,
		enableEndpoint: 1,
		rule1:          cfg.Rule1MinTrailingSilence,
		rule2:          cfg.Rule2MinTrailingSilence,
		rule3:          cfg.Rule3MinUtteranceLength,
		hotwordsScore:  1.5,
	}
}
