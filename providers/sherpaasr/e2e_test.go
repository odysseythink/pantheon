// E2E: real streaming ASR over the model's bundled test wav. Gated on
// PANTHEON_E2E_ROOT; exercises the full chain — downloader, dlopen with
// sibling preload, v1.10.30 config marshaling, waveform feed, endpoint
// detection and CTC text output.
package sherpaasr

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// loadWav parses a 16-bit PCM RIFF wav into mono float32 samples.
func loadWav(t *testing.T, path string) []float32 {
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read wav: %v", err)
	}
	if string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		t.Fatal("not a RIFF/WAVE file")
	}
	pos := 12
	var (
		channels   = 1
		sampleRate = 16000
		samples    []float32
	)
	for pos+8 <= len(raw) {
		id := string(raw[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		body := raw[pos+8 : min(pos+8+size, len(raw))]
		switch id {
		case "fmt ":
			channels = int(binary.LittleEndian.Uint16(body[2:4]))
			sampleRate = int(binary.LittleEndian.Uint32(body[4:8]))
		case "data":
			for i := 0; i+2 <= len(body); i += 2 {
				v := int16(binary.LittleEndian.Uint16(body[i : i+2]))
				samples = append(samples, float32(v)/32768.0)
			}
		}
		pos += 8 + size + size%2
	}
	if sampleRate != 16000 || channels != 1 {
		t.Fatalf("expect 16kHz mono, got %dHz x%d", sampleRate, channels)
	}
	return samples
}

func TestE2EStreamingASR(t *testing.T) {
	root := os.Getenv("PANTHEON_E2E_ROOT")
	if root == "" {
		t.Skip("PANTHEON_E2E_ROOT not set; skipping real-model e2e")
	}

	if !DepsAvailable(root) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		t.Log("downloading sherpa-onnx library ...")
		if err := DownloadLibrary(ctx, root, func(d, total int64) {
			t.Logf("  lib progress %d/%d bytes", d, total)
		}); err != nil {
			t.Fatalf("download library: %v", err)
		}
	}
	if _, err := os.Stat(filepath.Join(ModelDir(root, DefaultModel.ID), "manifest.json")); err != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		t.Log("downloading model ...")
		if err := DownloadModel(ctx, root, DefaultModel.ID, func(d, total int64) {
			t.Logf("  model progress %d/%d bytes", d, total)
		}); err != nil {
			t.Fatalf("download model: %v", err)
		}
	}

	cfg, err := ResolveModel(root, DefaultModel.ID)
	if err != nil {
		t.Fatalf("resolve model: %v", err)
	}
	rec, err := NewStreamingRecognizer(root, cfg)
	if err != nil {
		t.Fatalf("new recognizer: %v", err)
	}
	defer rec.Close()

	wav := loadWav(t, filepath.Join(ModelDir(root, DefaultModel.ID), "0.wav"))
	chunk := 1600 // 100ms
	var final string
	for i := 0; i < len(wav); i += chunk {
		end := min(i+chunk, len(wav))
		rec.AcceptWaveform(wav[i:end])
		for rec.IsReady() {
			rec.Decode()
		}
		if rec.IsEndpoint() {
			final = rec.Result().Text
			rec.Reset()
		}
	}
	// tail: flush remaining state
	rec.AcceptWaveform(make([]float32, 16000))
	for rec.IsReady() {
		rec.Decode()
	}
	if tail := rec.Result().Text; tail != "" {
		final = tail
	}
	t.Logf("recognized: %q", final)
	if final == "" {
		t.Fatal("expected non-empty transcript from the bundled test wav")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
