// video.go implements GenerateVideo. Reference shape decides the template:
// frame images present -> i2v (first/last frame); otherwise character
// reference images -> r2v; neither -> error (builtin MiniMax-H3 workflows
// are reference-driven, no pure t2v template).
package comfyui

import (
	"context"
	"fmt"
)

// VideoRequest describes one video generation.
type VideoRequest struct {
	Model  string
	Prompt string
	// NegativePrompt, when empty, falls back to DefaultNegativePrompt.
	NegativePrompt string
	Ratio          string // "16:9" ...; unknown values fall back to 9:16
	Seconds        float64
	// FrameDataURLs are first/last(/key) frames, order mapping to
	// REF_IMAGE_0..2 in i2v templates. Each is uploaded under a distinct
	// name — a shared name would let the last frame overwrite the first.
	FrameDataURLs []string
	// RefDataURLs are character reference images for r2v.
	RefDataURLs []string
	Seed        int64
}

// GenerateVideo runs the generation and returns the output video's location
// (download via Client.View or Client.ViewURL; the URL is safe to hand to
// non-ComfyUI-aware downloaders only when ComfyUI is network-reachable).
func (c *Client) GenerateVideo(ctx context.Context, t Templates, req VideoRequest) (OutputFile, error) {
	slug := NormalizeModelSlug(req.Model)
	hasFrames := countNonEmpty(req.FrameDataURLs) > 0
	hasRefs := countNonEmpty(req.RefDataURLs) > 0
	if !hasFrames && !hasRefs {
		return OutputFile{}, fmt.Errorf("comfyui video: need frame or reference images")
	}

	var videoRefs string
	var imageNames []string
	if hasFrames {
		videoRefs = "i2v"
		for i, du := range req.FrameDataURLs {
			if du == "" {
				imageNames = append(imageNames, "")
				continue
			}
			label := "frame"
			if i < len(frameLabels) {
				label = frameLabels[i]
			}
			name, err := c.UploadImageAs(ctx, du, "video_frame_"+label+".png")
			if err != nil {
				return OutputFile{}, fmt.Errorf("upload video frame %s: %w", label, err)
			}
			imageNames = append(imageNames, name)
		}
	} else {
		videoRefs = "r2v"
		for _, du := range req.RefDataURLs {
			if du == "" {
				continue
			}
			name, err := c.UploadImageAs(ctx, du, fmt.Sprintf("video_ref_%d.png", len(imageNames)))
			if err != nil {
				return OutputFile{}, fmt.Errorf("upload video reference: %w", err)
			}
			imageNames = append(imageNames, name)
		}
	}

	text, err := t.LoadVideoTemplate(slug, videoRefs)
	if err != nil {
		return OutputFile{}, err
	}
	dims, ok := VideoRatioDimensions[req.Ratio]
	if !ok {
		dims = VideoRatioDimensions["9:16"]
	}
	negative := req.NegativePrompt
	if negative == "" {
		negative = DefaultNegativePrompt
	}
	placeholders := map[string]any{
		"WIDTH":    dims[0] / 32 * 32,
		"HEIGHT":   dims[1] / 32 * 32,
		"LENGTH":   DeriveVideoLength(req.Seconds),
		"PROMPT":   req.Prompt,
		"NEGATIVE": negative,
		"SEED":     normalizeSeed(req.Seed),
		"N":        1,
	}
	for k, v := range ReferencePlaceholders(imageNames) {
		placeholders[k] = v
	}
	workflow, err := RenderWorkflow(text, placeholders)
	if err != nil {
		return OutputFile{}, err
	}
	return c.RunWorkflow(ctx, workflow)
}

// frameLabels name sequential frame uploads so they never overwrite each
// other; order matches i2v templates' first/last/key wiring.
var frameLabels = []string{"first", "last", "key"}

func countNonEmpty(in []string) int {
	n := 0
	for _, s := range in {
		if s != "" {
			n++
		}
	}
	return n
}
