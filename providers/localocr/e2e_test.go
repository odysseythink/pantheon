// E2E: real-model OCR over a locally rendered sample image. Gated on the
// PANTHEON_E2E_ROOT environment variable (the cache root the models are
// downloaded into); without it the test skips so CI stays offline.
package localocr

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestE2ERecognizeImage(t *testing.T) {
	root := os.Getenv("PANTHEON_E2E_ROOT")
	if root == "" {
		t.Skip("PANTHEON_E2E_ROOT not set; skipping real-model e2e")
	}
	imgPath := filepath.Join(root, "e2e", "sample.png")
	img, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatalf("prepare the sample image first (render_e2e_image.py): %v", err)
	}

	if !DepsAvailable(root) || !IsModelDownloaded(root, DetModel) || !IsModelDownloaded(root, RecModel) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		t.Log("downloading runtime + models ...")
		if err := DownloadModels(ctx, root, func(d, total int64) {
			t.Logf("  progress %d/%d bytes", d, total)
		}); err != nil {
			t.Fatalf("download: %v", err)
		}
	}

	regions, err := RecognizeImage(root, img)
	if err != nil {
		t.Fatalf("RecognizeImage: %v", err)
	}
	if len(regions) == 0 {
		t.Fatal("no text regions recognized")
	}
	var got []string
	for _, r := range regions {
		got = append(got, fmt.Sprintf("%q score=%.2f", r.Text, r.Score))
		t.Logf("region: box=%v text=%q score=%.3f", r.Box, r.Text, r.Score)
	}
	joined := strings.Join(got, " ")
	for _, want := range []string{"BOKI", "2026"} {
		if !strings.Contains(joined, want) {
			t.Errorf("expected %q in recognized text, got: %s", want, joined)
		}
	}
}
