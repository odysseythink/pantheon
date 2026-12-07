package localocr

import (
	"image"
	"math"
	"testing"
)

func TestCTCGreedy(t *testing.T) {
	// 3 类：0=blank, 1=A, 2=B（+ 尾部空格类，这里不设）
	c := &Charset{Glyphs: []string{"<blank>", "A", "B"}}
	// seq=6：blank A A blank B B → "AB"，得分 = (0.1+0.9+0.9+0.1+0.8+0.8)/6
	logits := []float32{
		0.9, 0.05, 0.05, // blank
		0.1, 0.9, 0.0, // A
		0.1, 0.9, 0.0, // A（与前帧同类 → 折叠）
		0.9, 0.05, 0.05, // blank
		0.1, 0.0, 0.9, // B
		0.1, 0.0, 0.9, // B（折叠）
	}
	res := c.CTCGreedy(logits, 6, 3)
	if res.Text != "AB" {
		t.Fatalf("解码结果 = %q，期望 \"AB\"", res.Text)
	}
	want := float32((0.9 + 0.9 + 0.9 + 0.9 + 0.9 + 0.9) / 6) // 每帧取到的 max 均值
	if math.Abs(float64(res.Score-want)) > 1e-6 {
		t.Fatalf("得分 = %v，期望 %v", res.Score, want)
	}
}

func TestCTCGreedyBlankTieLoses(t *testing.T) {
	c := &Charset{Glyphs: []string{"<blank>", "A"}}
	// 全帧 blank 与 A 等概率：任意字形优先于 blank（避免整段消失）
	logits := []float32{0.5, 0.5, 0.5, 0.5}
	res := c.CTCGreedy(logits, 2, 2)
	if res.Text != "A" {
		t.Fatalf("平局时 blank 应让位给字形；连续同类折叠后应为单 A，得到 %q", res.Text)
	}
}

func TestLoadCharset(t *testing.T) {
	c := LoadCharset("a\nb\n\n c\nd")
	if len(c.Glyphs) != 6 { // blank + a,b," c",d + 尾部空格
		t.Fatalf("字符集长度 = %d，期望 6：%v", len(c.Glyphs), c.Glyphs)
	}
	if c.Glyphs[len(c.Glyphs)-1] != " " {
		t.Fatalf("尾部空格类缺失：%q", c.Glyphs)
	}
}

func TestLetterboxShape(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 640, 320))
	plane, scale, rw, rh := letterbox(src, 960, 32)
	if scale != 1.0 {
		t.Fatalf("scale = %v，期望 1.0（640<960 不放大）", scale)
	}
	if plane.Ch != 3 || plane.H%32 != 0 || plane.W%32 != 0 {
		t.Fatalf("plane 形状异常：C=%d H=%d W=%d", plane.Ch, plane.H, plane.W)
	}
	if rw != 640 || rh != 320 {
		t.Fatalf("resized = %dx%d，期望 640x320", rw, rh)
	}
	if len(plane.Data) != 3*plane.H*plane.W {
		t.Fatalf("数据长度不匹配")
	}
}

func TestLetterboxUpscaleGuard(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 100, 50))
	_, scale, _, _ := letterbox(src, 960, 32)
	if scale != 1.0 {
		t.Fatalf("小图不应放大：scale=%v", scale)
	}
}

func TestCropAndResizeHeight(t *testing.T) {
	src := Plane{Ch: 3, H: 32, W: 64, Data: make([]float32, 3*32*64)}
	for i := range src.Data {
		src.Data[i] = 0.5
	}
	crop, ok := cropPlane(src, 8, 8, 32, 16)
	if !ok || crop.W != 32 || crop.H != 16 {
		t.Fatalf("crop 失败：%v %dx%d", ok, crop.W, crop.H)
	}
	line := resizePlaneHeight(crop, 48, 320)
	if line.H != 48 || line.W != 96 {
		t.Fatalf("等比放大错误：%dx%d，期望 48x96", line.H, line.W)
	}
	// 全 0.5 的图缩放后仍应为 0.5
	for i := range line.Data {
		if line.Data[i] != 0.5 {
			t.Fatalf("缩放破坏了均匀值 @%d: %v", i, line.Data[i])
		}
	}
}

func TestDbnetPostProcess(t *testing.T) {
	// 16x8 概率图，一个 4x4 的连通块概率 1.0，scale=1 → 原图坐标相同
	const w, h = 16, 8
	prob := make([]float32, w*h)
	for y := 2; y < 6; y++ {
		for x := 3; x < 7; x++ {
			prob[y*w+x] = 1.0
		}
	}
	boxes := dbnetPostProcess(prob, w, h, 1.0, 0.3)
	if len(boxes) != 1 {
		t.Fatalf("检测框数 = %d，期望 1", len(boxes))
	}
	got := boxes[0].Rect
	// unclip：4x4 核 area=16、perimeter=16 → offset = 16*2.0/16 = 2，向四周扩 2
	if got.Min.X != 1 || got.Min.Y != 0 || got.Max.X != 9 || got.Max.Y != 8 {
		t.Fatalf("包围盒 = %v，期望 unclip 后 (1,0)-(9,8)", got)
	}
	if boxes[0].Score != 1.0 {
		t.Fatalf("分数 = %v", boxes[0].Score)
	}
}

func TestDbnetSortReadingOrder(t *testing.T) {
	in := []TextBox{
		{Rect: image.Rect(10, 20, 50, 40)},
		{Rect: image.Rect(0, 0, 30, 15)},
		{Rect: image.Rect(60, 0, 90, 15)},
	}
	sortBoxes(in)
	if in[0].Rect.Min.X != 0 || in[1].Rect.Min.X != 60 || in[2].Rect.Min.Y != 20 {
		t.Fatalf("阅读顺序排序错误：%v", in)
	}
}
