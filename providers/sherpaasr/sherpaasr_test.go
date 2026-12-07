package sherpaasr

import (
	"runtime"
	"testing"
	"unsafe"
)

func TestLibNamePerPlatform(t *testing.T) {
	switch runtime.GOOS {
	case "windows":
		if LibName() != "sherpa-onnx-c-api.dll" {
			t.Fatalf("got %s", LibName())
		}
	case "darwin":
		if LibName() != "libsherpa-onnx-c-api.dylib" {
			t.Fatalf("got %s", LibName())
		}
	default:
		if LibName() != "libsherpa-onnx-c-api.so" {
			t.Fatalf("got %s", LibName())
		}
	}
}

func TestValidateConfig(t *testing.T) {
	if err := validateConfig(&RecognizerConfig{}); err == nil {
		t.Fatal("缺 tokens 应报错")
	}
	if err := validateConfig(&RecognizerConfig{TokensFile: "t.txt"}); err == nil {
		t.Fatal("缺模型文件应报错")
	}
	if err := validateConfig(&RecognizerConfig{
		TokensFile: "t.txt", EncoderFile: "e.onnx", DecoderFile: "d.onnx", JoinerFile: "j.onnx",
	}); err != nil {
		t.Fatalf("完整配置不应报错: %v", err)
	}
}

// dlopen 缺库时应返回 nil resolver（而非 panic），NewStreamingRecognizer
// 会以 dlopen 错误拒绝 —— 库与模型就位后由 e2e 覆盖真实链路。
func TestDlopenMissingLibrary(t *testing.T) {
	if dlopen("/nonexistent/libsherpa-onnx.dylib") != nil {
		t.Fatal("缺失库应返回 nil")
	}
}

// TestCConfigLayout pins the Go struct against the v1.10.30 c-api.h offsets
// (64-bit). Any sherpa-onnx upgrade must re-run this against the new header.
func TestCConfigLayout(t *testing.T) {
	if got := unsafe.Sizeof(cOnlineRecognizerConfig{}); got != 232 {
		t.Fatalf("struct size = %d, want 232 (v1.10.30 layout)", got)
	}
	checks := []struct {
		name   string
		offset uintptr
	}{
		{"encoder", 8},
		{"joiner", 24},
		{"zipCtcModel", 48},
		{"tokens", 56},
		{"numThreads", 64},
		{"provider", 72},
		{"tokensBufSize", 120},
		{"decodingMethod", 128},
		{"enableEndpoint", 140},
		{"rule1", 144},
		{"hotwordsFile", 160},
		{"cfdGraph", 176},
		{"ruleFsts", 192},
		{"blankPenalty", 208},
		{"hotwordsBufSize", 224},
	}
	for _, c := range checks {
		var off uintptr
		switch c.name {
		case "encoder":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.encoder)
		case "joiner":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.joiner)
		case "zipCtcModel":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.zipCtcModel)
		case "tokens":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.tokens)
		case "numThreads":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.numThreads)
		case "provider":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.provider)
		case "tokensBufSize":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.tokensBufSize)
		case "decodingMethod":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.decodingMethod)
		case "enableEndpoint":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.enableEndpoint)
		case "rule1":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.rule1)
		case "hotwordsFile":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.hotwordsFile)
		case "cfdGraph":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.cfdGraph)
		case "ruleFsts":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.ruleFsts)
		case "blankPenalty":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.blankPenalty)
		case "hotwordsBufSize":
			off = unsafe.Offsetof(cOnlineRecognizerConfig{}.hotwordsBufSize)
		}
		if off != c.offset {
			t.Errorf("%s offset = %d, want %d", c.name, off, c.offset)
		}
	}
}

// TestBuildCConfigStrings 验证字符串按 NUL 结尾拷贝且默认值生效。
func TestBuildCConfigStrings(t *testing.T) {
	cfg := RecognizerConfig{
		TokensFile: "tokens.txt", EncoderFile: "e.onnx", DecoderFile: "d.onnx", JoinerFile: "j.onnx",
		Rule1MinTrailingSilence: 2.4, Rule2MinTrailingSilence: 1.2, Rule3MinUtteranceLength: 20,
	}
	if err := validateConfig(&cfg); err != nil {
		t.Fatal(err)
	}
	c := buildCConfig(cfg)
	goStr := func(p *byte) string {
		if p == nil {
			return ""
		}
		buf := unsafe.Slice(p, 1<<20)
		for i, b := range buf {
			if b == 0 {
				return string(buf[:i])
			}
		}
		return ""
	}
	for _, tc := range []struct{ name, got, want string }{
		{"tokens", goStr(c.tokens), "tokens.txt"},
		{"encoder", goStr(c.encoder), "e.onnx"},
		{"decodingMethod", goStr(c.decodingMethod), "modified_beam_search"},
	} {
		if tc.got != tc.want {
			t.Errorf("%s = %q, want %q", tc.name, tc.got, tc.want)
		}
	}
	if c.sampleRate != 16000 || c.numThreads != 1 || c.enableEndpoint != 1 {
		t.Errorf("defaults not applied: sr=%d threads=%d endpoint=%d", c.sampleRate, c.numThreads, c.enableEndpoint)
	}
	if c.rule1 != 2.4 || c.rule2 != 1.2 || c.rule3 != 20 {
		t.Errorf("endpoint rules not carried: %v %v %v", c.rule1, c.rule2, c.rule3)
	}
	if c.provider != nil || c.debug != 0 || c.pfEncoder != nil || c.zipCtcModel != nil {
		t.Error("unused v1.10.30 fields must stay zero")
	}
}
