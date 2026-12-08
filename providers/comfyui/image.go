// image.go implements GenerateImage: t2i when no references are supplied,
// i2i (image-edit semantics) when they are. Output bytes are returned
// directly so callers decide their own persistence (b64, file, blob store).
package comfyui

import (
	"context"
	"fmt"
	"time"
)

// ImageRequest describes one image generation.
type ImageRequest struct {
	Model string // display name; slug-normalized for template lookup
	// Prompt is the positive prompt. NegativePrompt, when empty, falls
	// back to DefaultNegativePrompt.
	Prompt         string
	NegativePrompt string
	Ratio          string // "16:9" ... (ignored when Size is set)
	// Size ("WxH") wins over Ratio when non-empty, matching the Python
	// lineage's requested_size precedence.
	Size              string
	ResolutionProfile string // "" or "high" (1.25x scale)
	// ReferenceDataURLs switch the template from t2i to i2i when non-empty;
	// order maps to REF_IMAGE_0..15 with last-valid fallback.
	ReferenceDataURLs []string
	// Seed <= 0 means "random each run" (timestamp-based, kept inside
	// int31 so JS-side consumers see a safe integer).
	Seed int64
}

// GenerateImage runs the generation and returns the first output image's
// bytes (PNG for the builtin noctqa workflows).
func (c *Client) GenerateImage(ctx context.Context, t Templates, req ImageRequest) ([]byte, error) {
	slug := NormalizeModelSlug(req.Model)
	text, err := t.LoadImageTemplate(slug, len(req.ReferenceDataURLs) > 0)
	if err != nil {
		return nil, err
	}
	refs := make([]string, 0, len(req.ReferenceDataURLs))
	for i, du := range req.ReferenceDataURLs {
		if du == "" {
			continue
		}
		name, err := c.UploadImageAs(ctx, du, fmt.Sprintf("ref_%d.png", i))
		if err != nil {
			return nil, fmt.Errorf("upload reference %d: %w", i, err)
		}
		refs = append(refs, name)
	}
	width, height, err := DeriveImageDimensions(req.Ratio, req.ResolutionProfile, req.Size)
	if err != nil {
		return nil, err
	}
	negative := req.NegativePrompt
	if negative == "" {
		negative = DefaultNegativePrompt
	}
	placeholders := map[string]any{
		"WIDTH":    width,
		"HEIGHT":   height,
		"LENGTH":   DeriveVideoLength(0), // placeholder completeness; image templates ignore it
		"PROMPT":   req.Prompt,
		"NEGATIVE": negative,
		"SEED":     normalizeSeed(req.Seed),
		"N":        1,
	}
	for k, v := range ReferencePlaceholders(refs) {
		placeholders[k] = v
	}
	workflow, err := RenderWorkflow(text, placeholders)
	if err != nil {
		return nil, err
	}
	out, err := c.RunWorkflow(ctx, workflow)
	if err != nil {
		return nil, err
	}
	return c.View(ctx, out)
}

// normalizeSeed resolves "random" seeds at request time.
func normalizeSeed(seed int64) int64 {
	if seed > 0 {
		return seed
	}
	return time.Now().UnixNano() & 0x7fffffff
}
