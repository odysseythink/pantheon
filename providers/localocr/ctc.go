package localocr

import "strings"

// Charset maps class indices to glyphs for CTC decoding. Layout follows the
// PaddleOCR convention: index 0 is blank, index 1..N-1 come from dict.txt,
// and the final index is a trailing space (rec charset adds it implicitly).
type Charset struct {
	Glyphs []string // index → glyph; index 0 is CTC blank
}

// LoadCharset parses dict.txt (one glyph per line; special tokens like
// "#~!@#$%^&*" are literal lines, empty lines are skipped).
func LoadCharset(raw string) *Charset {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	glyphs := []string{"<blank>"}
	for _, line := range lines {
		line = strings.TrimRight(line, "\n")
		if line == "" {
			continue
		}
		glyphs = append(glyphs, line)
	}
	glyphs = append(glyphs, " ") // trailing space class
	return &Charset{Glyphs: glyphs}
}

// DecodeResult is one CTC greedy decode outcome.
type DecodeResult struct {
	Text  string
	Score float32 // mean per-frame max prob over emitted frames
}

// CTCGreedy decodes a (seq, classes) logits matrix with greedy argmax and
// blank collapsing. Frames whose argmax == 0 (blank) are dropped, repeated
// identical labels collapse to one.
func (c *Charset) CTCGreedy(logits []float32, seq, classes int) DecodeResult {
	if seq <= 0 || classes <= 1 || len(logits) < seq*classes {
		return DecodeResult{}
	}
	var (
		b         strings.Builder
		totalProb float64
		frames    int // 字形帧数（blank 帧不计入置信度）
		prev      = -1
	)
	for s := 0; s < seq; s++ {
		base := s * classes
		// 完整 argmax（blank 参与竞争）；平局时字形胜出（>= 比较让 k>=1
		// 覆盖 k=0），保证 blank 帧也能正确切断相邻同类字形
		best, bestProb := 0, logits[base]
		for k := 1; k < classes; k++ {
			if p := logits[base+k]; p >= bestProb {
				best, bestProb = k, p
			}
		}
		if best != 0 {
			totalProb += float64(bestProb)
			frames++
		}
		if best == prev {
			continue
		}
		prev = best
		if best > 0 && best < len(c.Glyphs) {
			b.WriteString(c.Glyphs[best])
		}
	}
	if frames == 0 {
		return DecodeResult{}
	}
	return DecodeResult{Text: b.String(), Score: float32(totalProb / float64(frames))}
}
