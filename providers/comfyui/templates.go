// templates.go manages workflow JSON templates: slug normalization,
// {{KEY}} placeholder rendering, and ratio/length derivation.
// Template selection and placeholder semantics mirror the Python lineage
// (app/core/integrations/comfyui/workflows.py) so templates stay portable
// between the two runtimes.
package comfyui

import (
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"math"
	"regexp"
	"strconv"
	"strings"
)

//go:embed workflows/*.json
var builtinWorkflows embed.FS

// BuiltinTemplates returns the embedded workflow templates as an fs.FS
// rooted at the templates directory. Callers may also supply their own
// fs.FS via Templates to extend or override.
func BuiltinTemplates() fs.FS {
	sub, err := fs.Sub(builtinWorkflows, "workflows")
	if err != nil {
		return nil
	}
	return sub
}

// Templates selects workflow templates from an fs.FS (files named
// "<slug>[_<suffix>].json"); a nil FS falls back to the embedded set.
type Templates struct{ FS fs.FS }

func (t Templates) fs() fs.FS {
	if t.FS != nil {
		return t.FS
	}
	return BuiltinTemplates()
}

// ImageRatioDimensions mirrors the Python lineage's _IMAGE_RATIO_DIMENSIONS.
var ImageRatioDimensions = map[string][2]int{
	"16:9": {1536, 1024},
	"4:3":  {1536, 1152},
	"1:1":  {1024, 1024},
	"3:4":  {1024, 1536},
	"9:16": {1024, 1536},
	"21:9": {1792, 768},
	"3:2":  {1536, 1024},
	"2:3":  {1024, 1536},
}

// VideoRatioDimensions mirrors the Python lineage's _VIDEO_RATIO_DIMENSIONS.
var VideoRatioDimensions = map[string][2]int{
	"16:9": {1344, 768},
	"4:3":  {1024, 768},
	"1:1":  {768, 768},
	"3:4":  {768, 1024},
	"9:16": {768, 1344},
	"21:9": {1792, 768},
}

// slugVersionRe matches "_v1", "-v1.2" style suffixes on model names.
var slugVersionRe = regexp.MustCompile(`[_\-]v\d+(\.\d+)?.*$`)

// sizeRe parses "1792x1024" requested sizes.
var sizeRe = regexp.MustCompile(`^(\d+)\s*x\s*(\d+)$`)

// NormalizeModelSlug turns a display name into a template file prefix:
// lowercase, spaces to underscores, version suffix stripped. Examples:
// "NoctQA V1" -> "noctqa"; "comfyui-noctqa" (no version suffix) stays.
func NormalizeModelSlug(model string) string {
	slug := strings.ToLower(strings.TrimSpace(model))
	slug = strings.ReplaceAll(slug, " ", "_")
	slug = slugVersionRe.ReplaceAllString(slug, "")
	slug = strings.Trim(slug, "_- ")
	if slug == "" {
		return "default"
	}
	return slug
}

// DeriveImageDimensions computes workflow width/height for image generation:
// requested_size ("WxH") wins; otherwise ratio lookup (default 9:16);
// resolution_profile=high scales by 1.25; everything rounds down to 32.
func DeriveImageDimensions(ratio, resolutionProfile, requestedSize string) (width, height int, err error) {
	if requestedSize != "" {
		m := sizeRe.FindStringSubmatch(requestedSize)
		if m == nil {
			return 0, 0, fmt.Errorf("invalid size format: %q", requestedSize)
		}
		width, _ = strconv.Atoi(m[1])
		height, _ = strconv.Atoi(m[2])
	} else {
		if ratio == "" {
			ratio = "9:16"
		}
		wh, ok := ImageRatioDimensions[ratio]
		if !ok {
			wh = [2]int{1024, 1536}
		}
		width, height = wh[0], wh[1]
	}
	if resolutionProfile == "high" {
		width = int(float64(width)*1.25) / 32 * 32
		height = int(float64(height)*1.25) / 32 * 32
	}
	return width / 32 * 32, height / 32 * 32, nil
}

// DeriveVideoLength computes frame count for video workflows: 24fps,
// rounded up to the 17-frame MiniMax-H3 grid. seconds<=0 falls back to 5.
func DeriveVideoLength(seconds float64) int {
	if seconds <= 0 {
		seconds = 5
	}
	return int(math.Ceil(seconds*24/17)) * 17
}

// LoadImageTemplate picks a generation template: "{slug}.json" first, then
// "{slug}_{i2i|t2i}.json" by reference shape.
func (t Templates) LoadImageTemplate(slug string, hasRefs bool) (string, error) {
	suffix := "t2i"
	if hasRefs {
		suffix = "i2i"
	}
	return t.load(slug, "image", slug+".json", slug+"_"+suffix+".json")
}

// LoadVideoTemplate picks a video template. r2v strictly requires
// "{slug}_r2v.json" — a silent fallback to i2v would drop the reference
// images (the Python lineage learned this the hard way). Otherwise
// "{slug}.json" then "{slug}_i2v.json".
func (t Templates) LoadVideoTemplate(slug, videoRefs string) (string, error) {
	if videoRefs == "r2v" {
		return t.load(slug, "video r2v", slug+"_r2v.json")
	}
	return t.load(slug, "video", slug+".json", slug+"_i2v.json")
}

// LoadMattingTemplate picks a background-removal template ("{slug}.json"
// first, then "{slug}_matting.json"). Builtin: matting.json.
func (t Templates) LoadMattingTemplate(slug string) (string, error) {
	return t.load(slug, "matting", slug+".json", slug+"_matting.json")
}

func (t Templates) load(slug, kind string, candidates ...string) (string, error) {
	for _, name := range candidates {
		if name == "" {
			continue
		}
		if data, err := fs.ReadFile(t.fs(), name); err == nil {
			return string(data), nil
		}
	}
	available, _ := fs.Glob(t.fs(), "*.json")
	return "", fmt.Errorf("no comfyui %s workflow for model slug %q. available: %v", kind, slug, available)
}

// RenderWorkflow replaces {{KEY}} placeholders with JSON-encoded values and
// parses the result. Values carry JSON semantics (strings gain quotes,
// numbers stay bare), matching the Python lineage's _render_template.
//
// Two placeholder styles are supported: bare ({{KEY}} inside a JSON value
// position, used by the generation/video templates) and quoted ("{{KEY}}"
// inside string positions, used by the matting template). For quoted
// placeholders with string values the encoding quotes are stripped, so the
// same map works for both styles.
func RenderWorkflow(templateText string, placeholders map[string]any) (map[string]any, error) {
	rendered := templateText
	for key, value := range placeholders {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("encode placeholder %s: %w", key, err)
		}
		if _, ok := value.(string); ok && strings.Contains(rendered, `"`+"{{"+key+`}}"`) {
			// Quoted style: the template's own quotes pair with the
			// JSON-encoded value's quotes, so substitute raw as-is.
			rendered = strings.ReplaceAll(rendered, `"`+"{{"+key+`}}"`, string(raw))
			continue
		}
		rendered = strings.ReplaceAll(rendered, "{{"+key+"}}", string(raw))
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(rendered), &out); err != nil {
		snippet := rendered
		if len(snippet) > 200 {
			snippet = snippet[:200]
		}
		return nil, fmt.Errorf("rendered workflow is not valid JSON: %w. snippet=%q", err, snippet)
	}
	return out, nil
}

// ReferencePlaceholders fills REF_IMAGE_0..15 placeholders: missing entries
// fall back to the last valid name (mirrors the Python lineage so templates
// referencing higher indexes still resolve when fewer refs are supplied).
func ReferencePlaceholders(imageNames []string) map[string]any {
	fallback := ""
	for _, name := range imageNames {
		if name != "" {
			fallback = name
		}
	}
	out := make(map[string]any, 16)
	for i := 0; i < 16; i++ {
		name := fallback
		if i < len(imageNames) && imageNames[i] != "" {
			name = imageNames[i]
		}
		out[fmt.Sprintf("REF_IMAGE_%d", i)] = name
	}
	return out
}
