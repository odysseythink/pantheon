package sherpaasr

import (
	"runtime"
	"testing"
)

func TestLibNamePerPlatform(t *testing.T) {
	switch runtime.GOOS {
	case "windows":
		if LibName() != "sherpa-onnx.dll" {
			t.Fatalf("got %s", LibName())
		}
	case "darwin":
		if LibName() != "libsherpa-onnx.dylib" {
			t.Fatalf("got %s", LibName())
		}
	default:
		if LibName() != "libsherpa-onnx.so" {
			t.Fatalf("got %s", LibName())
		}
	}
}

func TestValidateConfig(t *testing.T) {
	if err := validateConfig(RecognizerConfig{}); err == nil {
		t.Fatal("缺 tokens 应报错")
	}
	if err := validateConfig(RecognizerConfig{TokensFile: "t.txt"}); err == nil {
		t.Fatal("缺模型文件应报错")
	}
	if err := validateConfig(RecognizerConfig{
		TokensFile: "t.txt", EncoderFile: "e.onnx", DecoderFile: "d.onnx", JoinerFile: "j.onnx",
	}); err != nil {
		t.Fatalf("完整配置不应报错: %v", err)
	}
}

// dlopen 缺库时应返回 nil resolver（而非 panic），NewStreamingRecognizer
// 会以 ErrConfigLayoutPending 拒绝 —— 库与模型就位后由 e2e 覆盖真实链路。
func TestDlopenMissingLibrary(t *testing.T) {
	if dlopen("/nonexistent/libsherpa-onnx.dylib") != nil {
		t.Fatal("缺失库应返回 nil")
	}
}
