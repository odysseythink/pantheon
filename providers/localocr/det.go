package localocr

import "image"

// TextBox is one detected text line in original-image coordinates.
type TextBox struct {
	Rect  image.Rectangle
	Score float32 // DBNet mean prob inside the box
}

// dbnetPostProcess extracts text boxes from the det probability map.
// v0 strategy: binarize at threshold, flood-fill connected components,
// take axis-aligned bounding boxes (no polygon unfolding — v0 keeps boxes
// rectilinear; curved text lines degrade to their enclosing rect), then
// map back through the letterbox scale/offset.
func dbnetPostProcess(prob []float32, w, h int, scale float64, thresh float32) []TextBox {
	bin := make([]bool, w*h)
	for i, v := range prob {
		bin[i] = v >= thresh
	}
	visited := make([]bool, w*h)
	var boxes []TextBox
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			idx := y*w + x
			if !bin[idx] || visited[idx] {
				continue
			}
			box, score, area := floodFill(bin, visited, w, h, x, y, prob)
			if area < minDetArea {
				continue
			}
			// unclip：DBNet 概率图是收缩后的文本核，必须按官方公式扩回
			// 原文本区域（offset = area*ratio/perimeter），否则框截断字形。
			box = unclipRect(box, area, unclipRatio, w, h)
			// 过滤过小的伪影；映射回原图坐标
			origX0 := int(float64(box.Min.X) / scale)
			origY0 := int(float64(box.Min.Y) / scale)
			origX1 := int(float64(box.Max.X) / scale)
			origY1 := int(float64(box.Max.Y) / scale)
			if origX1-origX0 < minBoxSide || origY1-origY0 < minBoxSide {
				continue
			}
			boxes = append(boxes, TextBox{Rect: image.Rect(origX0, origY0, origX1, origY1), Score: score})
		}
	}
	sortBoxes(boxes)
	return boxes
}

const (
	minDetArea  = 12 // det 图上的最小连通域面积（bin 像素）
	minBoxSide  = 3  // 原图坐标下的最小边长
	unclipRatio = 2.0 // DBNet unclip 系数（PaddleOCR det 默认 1.5~2.0）
)

// unclipRect expands the flood-fill bounding box by the DBNet unclip offset
// (area*ratio/perimeter), clamped to the prob-map bounds. This is the
// rectilinear equivalent of the polygon Vatti-clipping offset.
func unclipRect(box image.Rectangle, area int, ratio float64, w, h int) image.Rectangle {
	perimeter := 2 * (box.Dx() + box.Dy())
	if perimeter <= 0 || area <= 0 {
		return box
	}
	off := int(float64(area)*ratio/float64(perimeter) + 0.5)
	if off <= 0 {
		return box
	}
	minX := max(box.Min.X-off, 0)
	minY := max(box.Min.Y-off, 0)
	maxX := min(box.Max.X+off, w)
	maxY := min(box.Max.Y+off, h)
	return image.Rect(minX, minY, maxX, maxY)
}

// floodFill 迭代式四邻域泛洪，返回包围盒与域内平均概率。
func floodFill(bin []bool, visited []bool, w, h, sx, sy int, prob []float32) (image.Rectangle, float32, int) {
	stack := []int{sy*w + sx}
	visited[sy*w+sx] = true
	var (
		minX, minY = w, h
		maxX, maxY = 0, 0
		sum        float64
		area       int
	)
	for len(stack) > 0 {
		idx := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		x, y := idx%w, idx/w
		area++
		sum += float64(prob[idx])
		if x < minX {
			minX = x
		}
		if x > maxX {
			maxX = x
		}
		if y < minY {
			minY = y
		}
		if y > maxY {
			maxY = y
		}
		if x > 0 && bin[idx-1] && !visited[idx-1] {
			visited[idx-1] = true
			stack = append(stack, idx-1)
		}
		if x < w-1 && bin[idx+1] && !visited[idx+1] {
			visited[idx+1] = true
			stack = append(stack, idx+1)
		}
		if y > 0 && bin[idx-w] && !visited[idx-w] {
			visited[idx-w] = true
			stack = append(stack, idx-w)
		}
		if y < h-1 && bin[idx+w] && !visited[idx+w] {
			visited[idx+w] = true
			stack = append(stack, idx+w)
		}
	}
	if area == 0 {
		return image.Rectangle{}, 0, 0
	}
	return image.Rect(minX, minY, maxX+1, maxY+1), float32(sum / float64(area)), area
}

// sortBoxes reads top-to-bottom, then left-to-right (票据阅读顺序).
func sortBoxes(boxes []TextBox) {
	for i := 1; i < len(boxes); i++ {
		for j := i; j > 0; j-- {
			a, b := boxes[j-1], boxes[j]
			if a.Rect.Min.Y < b.Rect.Min.Y ||
				(a.Rect.Min.Y == b.Rect.Min.Y && a.Rect.Min.X <= b.Rect.Min.X) {
				break
			}
			boxes[j-1], boxes[j] = b, a
		}
	}
}
