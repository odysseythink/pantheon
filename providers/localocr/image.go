package localocr

import (
	"bytes"
	"fmt"
	"image"
	"math"

	// stdlib decoders only, no extra dependencies; blank-imported to
	// register their formats with image.Decode.
	_ "image/jpeg"
	_ "image/png"
)

// Plane is a channel-first image buffer (C,H,W) with float32 samples in
// [0,1] unless noted. OCR ONNX graphs take NHWC or NCHW depending on the
// export; this package produces NCHW (PaddleOCR convention).
type Plane struct {
	Ch, H, W int
	Data     []float32
}

// decodeImage loads PNG/JPEG bytes into an image (stdlib decoders only, no
// extra dependencies).
func decodeImage(b []byte) (image.Image, error) {
	img, _, err := image.Decode(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("decode image: %w", err)
	}
	return img, nil
}

// letterbox scales src to fit maxSide (long edge) and pads to a multiple of
// stride (det) or an exact height (rec, width variable). Returns the plane
// plus the scale factor and padding, so boxes can be mapped back.
func letterbox(src image.Image, maxSide, stride int) (Plane, float64, int, int) {
	b := src.Bounds()
	origW, origH := b.Dx(), b.Dy()
	if origW <= 0 || origH <= 0 {
		return Plane{}, 0, 0, 0
	}
	scale := math.Min(float64(maxSide)/float64(max(origW, origH)), 1.0)
	resizedW := int(math.Round(float64(origW) * scale))
	resizedH := int(math.Round(float64(origH) * scale))
	if resizedW < 1 {
		resizedW = 1
	}
	if resizedH < 1 {
		resizedH = 1
	}
	padW := ((resizedW + stride - 1) / stride) * stride
	padH := ((resizedH + stride - 1) / stride) * stride
	if padW < stride {
		padW = stride
	}
	if padH < stride {
		padH = stride
	}

	plane := Plane{Ch: 3, H: padH, W: padW, Data: make([]float32, 3*padH*padW)}
	// Bilinear resample (std golang.org/x/image/draw is not CGO-free-critical
	// here, but a hand-rolled loop avoids an extra dependency).
	dst := resizeBilinear(src, resizedW, resizedH)
	r := dst.RGBAAt //nolint:staticcheck // see below
	_ = r
	fillNCHWFromRGBA(plane, dst)
	return plane, scale, resizedW, resizedH
}

// resizeBilinear maps dst pixels back into src (inverse mapping, clamp).
func resizeBilinear(src image.Image, w, h int) *image.RGBA {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	if sw == 0 || sh == 0 {
		return dst
	}
	xRatio := float64(sw) / float64(w)
	yRatio := float64(sh) / float64(h)
	for y := 0; y < h; y++ {
		fy := (float64(y)+0.5)*yRatio - 0.5
		if fy < 0 {
			fy = 0
		}
		y0, y1 := int(fy), minInt(int(fy)+1, sh-1)
		ly := fy - float64(y0)
		for x := 0; x < w; x++ {
			fx := (float64(x)+0.5)*xRatio - 0.5
			if fx < 0 {
				fx = 0
			}
			x0, x1 := int(fx), minInt(int(fx)+1, sw-1)
			lx := fx - float64(x0)
			c00 := src.At(b.Min.X+x0, b.Min.Y+y0)
			c10 := src.At(b.Min.X+x1, b.Min.Y+y0)
			c01 := src.At(b.Min.X+x0, b.Min.Y+y1)
			c11 := src.At(b.Min.X+x1, b.Min.Y+y1)
			r00, g00, b00, _ := c00.RGBA()
			r10, g10, b10, _ := c10.RGBA()
			r01, g01, b01, _ := c01.RGBA()
			r11, g11, b11, _ := c11.RGBA()
			topR := float64(r00>>8)*(1-lx) + float64(r10>>8)*lx
			topG := float64(g00>>8)*(1-lx) + float64(g10>>8)*lx
			topB := float64(b00>>8)*(1-lx) + float64(b10>>8)*lx
			botR := float64(r01>>8)*(1-lx) + float64(r11>>8)*lx
			botG := float64(g01>>8)*(1-lx) + float64(g11>>8)*lx
			botB := float64(b01>>8)*(1-lx) + float64(b11>>8)*lx
			i := dst.PixOffset(x, y)
			dst.Pix[i] = clampByte(lerp(topR, botR, ly))
			dst.Pix[i+1] = clampByte(lerp(topG, botG, ly))
			dst.Pix[i+2] = clampByte(lerp(topB, botB, ly))
			dst.Pix[i+3] = 0xFF
		}
	}
	return dst
}

// fillNCHWFromRGBA packs an RGBA image into CHW float32 (RGB order, [0,1]).
func fillNCHWFromRGBA(plane Plane, img *image.RGBA) {
	w, h := plane.W, plane.H
	for y := 0; y < h && y < img.Bounds().Dy(); y++ {
		for x := 0; x < w && x < img.Bounds().Dx(); x++ {
			i := img.PixOffset(x, y)
			r := float32(img.Pix[i]) / 255
			g := float32(img.Pix[i+1]) / 255
			b := float32(img.Pix[i+2]) / 255
			plane.Data[y*w+x] = r
			plane.Data[w*h+y*w+x] = g
			plane.Data[2*w*h+y*w+x] = b
		}
	}
}

// cropPlane extracts a sub-rectangle (channel-first) as a new plane.
func cropPlane(p Plane, x, y, w, h int) (Plane, bool) {
	if x < 0 || y < 0 || w <= 0 || h <= 0 || x+w > p.W || y+h > p.H {
		return Plane{}, false
	}
	out := Plane{Ch: p.Ch, H: h, W: w, Data: make([]float32, p.Ch*h*w)}
	for c := 0; c < p.Ch; c++ {
		base := c * p.H * p.W
		obase := c * h * w
		for yy := 0; yy < h; yy++ {
			copy(out.Data[obase+yy*w:obase+(yy+1)*w], p.Data[base+(y+yy)*p.W+x:base+(y+yy)*p.W+x+w])
		}
	}
	return out, true
}

// resizePlaneHeight letterboxes a cropped line to a fixed height keeping the
// aspect ratio, clamping the width to maxW (rec stage convention).
func resizePlaneHeight(p Plane, targetH, maxW int) Plane {
	scale := float64(targetH) / float64(p.H)
	tw := int(math.Round(float64(p.W) * scale))
	if tw < 1 {
		tw = 1
	}
	if tw > maxW {
		tw = maxW
	}
	out := Plane{Ch: p.Ch, H: targetH, W: tw, Data: make([]float32, p.Ch*targetH*tw)}
	for c := 0; c < p.Ch; c++ {
		base := c * p.H * p.W
		obase := c * targetH * tw
		for y := 0; y < targetH; y++ {
			fy := (float64(y)+0.5)/scale - 0.5
			if fy < 0 {
				fy = 0
			}
			y0, y1 := int(fy), minInt(int(fy)+1, p.H-1)
			ly := fy - float64(y0)
			for x := 0; x < tw; x++ {
				fx := (float64(x)+0.5)/scale - 0.5
				if fx < 0 {
					fx = 0
				}
				if fx > float64(p.W-1) {
					fx = float64(p.W - 1)
				}
				x0, x1 := int(fx), minInt(int(fx)+1, p.W-1)
				lx := fx - float64(x0)
				v00 := p.Data[base+y0*p.W+x0]
				v10 := p.Data[base+y0*p.W+x1]
				v01 := p.Data[base+y1*p.W+x0]
				v11 := p.Data[base+y1*p.W+x1]
				top := v00*(1-float32(lx)) + v10*float32(lx)
				bot := v01*(1-float32(lx)) + v11*float32(lx)
				out.Data[obase+y*tw+x] = top*(1-float32(ly)) + bot*float32(ly)
			}
		}
	}
	return out
}

func lerp(a, b, t float64) float64 { return a*(1-t) + b*t }
func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
func clampByte(v float64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v + 0.5)
}
