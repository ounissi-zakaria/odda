package browser

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/image/font"
	"golang.org/x/image/font/gofont/goregular"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// See ADR-0028, ADR-0029.
var (
	refBoxRe              = regexp.MustCompile(`\[ref=((?:f\d+)?e\d+)\]\s+\[box=(-?\d+),(-?\d+),(-?\d+),(-?\d+)\]`)
	annotationColor       = color.RGBA{255, 0, 255, 255}
	annotationTextColor   = color.RGBA{0, 0, 0, 255}
	annotationChipOutline = color.RGBA{255, 255, 255, 255}
	annotationFontSource  = sync.OnceValue(func() *opentype.Font {
		f, err := opentype.Parse(goregular.TTF)
		if err != nil {
			panic(err)
		}
		return f
	})
)

const (
	annotationStrokeWidth = 2
	annotationFontSize    = 13
)

func pyRound(f float64) int { return int(math.RoundToEven(f)) }

func pyMax(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func pyMin(a, b int) int {
	if a < b {
		return a
	}
	return b
}

func clipRect(img *image.RGBA, x0, y0, x1, y1 int) (int, int, int, int) {
	b := img.Bounds()
	if x0 < b.Min.X {
		x0 = b.Min.X
	}
	if y0 < b.Min.Y {
		y0 = b.Min.Y
	}
	if x1 > b.Max.X-1 {
		x1 = b.Max.X - 1
	}
	if y1 > b.Max.Y-1 {
		y1 = b.Max.Y - 1
	}
	return x0, y0, x1, y1
}

func fillRect(img *image.RGBA, x0, y0, x1, y1 int, c color.RGBA) {
	x0, y0, x1, y1 = clipRect(img, x0, y0, x1, y1)
	if x0 > x1 || y0 > y1 {
		return
	}
	draw.Draw(img, image.Rect(x0, y0, x1+1, y1+1), &image.Uniform{c}, image.Point{}, draw.Src)
}

func strokeRect(img *image.RGBA, x0, y0, x1, y1, w int, c color.RGBA) {
	x0, y0, x1, y1 = clipRect(img, x0, y0, x1, y1)
	if x0 > x1 || y0 > y1 {
		return
	}
	if w >= (x1-x0+1)/2 && w >= (y1-y0+1)/2 {
		fillRect(img, x0, y0, x1, y1, c)
		return
	}
	fillRect(img, x0, y0, x1, y0+w-1, c)
	fillRect(img, x0, y1-w+1, x1, y1, c)
	fillRect(img, x0, y0+w, x0+w-1, y1-w, c)
	fillRect(img, x1-w+1, y0+w, x1, y1-w, c)
}

func annotationFace(size int) (font.Face, error) {
	return opentype.NewFace(annotationFontSource(), &opentype.FaceOptions{
		Size: float64(size), DPI: 72, Hinting: font.HintingFull,
	})
}

// See ADR-0028, ADR-0029.
func drawAnnotations(pngBytes []byte, snapshotText string, dsf float64, target string) (string, error) {
	src, err := png.Decode(bytes.NewReader(pngBytes))
	if err != nil {
		return "", err
	}
	img := image.NewRGBA(image.Rect(0, 0, src.Bounds().Dx(), src.Bounds().Dy()))
	draw.Draw(img, img.Bounds(), src, src.Bounds().Min, draw.Src)
	strokeW := pyMax(1, pyRound(annotationStrokeWidth*dsf))
	face, err := annotationFace(pyMax(8, pyRound(annotationFontSize*dsf)))
	if err != nil {
		return "", err
	}
	rows := []string{}
	n := 0
	for _, line := range splitlines(snapshotText) {
		m := refBoxRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		ref := m[1]
		x, _ := strconv.Atoi(m[2])
		y, _ := strconv.Atoi(m[3])
		w, _ := strconv.Atoi(m[4])
		h, _ := strconv.Atoi(m[5])
		if w <= 0 || h <= 0 {
			continue
		}
		box := [4]int{
			pyRound(float64(x) * dsf), pyRound(float64(y) * dsf),
			pyRound(float64(x+w) * dsf), pyRound(float64(y+h) * dsf),
		}
		strokeRect(img, box[0], box[1], box[2], box[3], strokeW, annotationColor)
		n++
		label := strconv.Itoa(n)
		rows = append(rows, fmt.Sprintf("%d,%s,%d,%d,%d,%d", n, ref, x, y, w, h))
		bounds, _ := font.BoundString(face, label)
		pad := pyMax(1, pyRound(2*dsf))
		chipW := int(bounds.Max.X-bounds.Min.X)>>6 + 2*pad
		chipH := int(bounds.Max.Y-bounds.Min.Y)>>6 + 2*pad
		cx := pyMin(pyMax(box[0], 0), img.Bounds().Dx()-chipW)
		cy := pyMin(pyMax(box[1]-chipH-pad, 0), img.Bounds().Dy()-chipH)
		fillRect(img, cx, cy, cx+chipW, cy+chipH, annotationColor)
		strokeRect(img, cx, cy, cx+chipW, cy+chipH, pyMax(1, pyRound(dsf)), annotationChipOutline)
		d := &font.Drawer{Dst: img, Src: image.NewUniform(annotationTextColor), Face: face}
		d.Dot = fixed.P(cx+pad, cy+pad).Sub(fixed.Point26_6{X: bounds.Min.X, Y: bounds.Min.Y})
		d.DrawString(label)
	}
	f, err := os.Create(target)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err := jpeg.Encode(f, img, &jpeg.Options{Quality: 80}); err != nil {
		return "", err
	}
	if len(rows) == 0 {
		return "", nil
	}
	return strings.Join(append([]string{"n,ref,x,y,w,h"}, rows...), "\n"), nil
}
