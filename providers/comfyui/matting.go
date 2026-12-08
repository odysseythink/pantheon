// matting.go implements RemoveBackground on BiRefNet-style workflows:
// LoadImage -> LoadBackgroundRemovalModel -> RemoveBackground -> InvertMask
// -> JoinImageWithAlpha -> SaveImage, returning RGBA PNG bytes.
package comfyui

import (
	"context"
	"fmt"
)

// MattingRequest describes one background removal.
type MattingRequest struct {
	Model string // workflow slug; empty -> "matting" (builtin template)
	// ImageDataURL is the source image.
	ImageDataURL string
	// CutoutModel is the background-removal checkpoint name inside ComfyUI's
	// models/background_removal directory, e.g. "birefnet.safetensors".
	CutoutModel string
}

// RemoveBackground runs the matting workflow and returns the RGBA PNG bytes.
func (c *Client) RemoveBackground(ctx context.Context, t Templates, req MattingRequest) ([]byte, error) {
	if req.ImageDataURL == "" {
		return nil, fmt.Errorf("comfyui matting: empty image")
	}
	if req.CutoutModel == "" {
		req.CutoutModel = "birefnet.safetensors"
	}
	slug := req.Model
	if slug == "" {
		slug = "matting" // builtin template name
	}
	text, err := t.LoadMattingTemplate(slug)
	if err != nil {
		return nil, err
	}
	source, err := c.UploadImageAs(ctx, req.ImageDataURL, "matting_source.png")
	if err != nil {
		return nil, fmt.Errorf("upload matting source: %w", err)
	}
	workflow, err := RenderWorkflow(text, map[string]any{
		"SOURCE_IMAGE": source,
		"CUTOUT_MODEL": req.CutoutModel,
	})
	if err != nil {
		return nil, err
	}
	out, err := c.RunWorkflow(ctx, workflow)
	if err != nil {
		return nil, err
	}
	return c.View(ctx, out)
}
