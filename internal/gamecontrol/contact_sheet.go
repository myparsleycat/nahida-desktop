package gamecontrol

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"

	"golang.org/x/image/draw"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

func contactSheet(images [][]byte, samples []Variant, edge int) ([]byte, error) {
	cols := int(math.Ceil(math.Sqrt(float64(len(images)))))
	rows := (len(images) + cols - 1) / cols
	maxW, maxH := 160, 1
	tiles := make([]image.Image, len(images))
	for i, data := range images {
		img, err := png.Decode(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		tiles[i] = img
		maxW = max(maxW, img.Bounds().Dx())
		maxH = max(maxH, img.Bounds().Dy())
	}
	scale := min(1, float64(edge)/float64(max(maxW, maxH)), math.Sqrt(1200000/float64(maxW*maxH*len(images))))
	w, h := max(160, int(float64(maxW)*scale)), max(1, int(float64(maxH)*scale))
	const gutter = 6
	sheet := image.NewRGBA(image.Rect(0, 0, cols*(w+gutter)+gutter, rows*(h+26+gutter)+gutter))
	draw.Draw(sheet, sheet.Bounds(), image.NewUniform(color.RGBA{21, 25, 33, 255}), image.Point{}, draw.Src)
	caption := font.Drawer{Dst: sheet, Src: image.White, Face: basicfont.Face7x13}
	for i, img := range tiles {
		x, y := gutter+i%cols*(w+gutter), gutter+i/cols*(h+26+gutter)
		b := img.Bounds()
		tw, th := max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))
		rect := image.Rect(0, 0, tw, th).Add(image.Pt(x+(w-tw)/2, y+(h-th)/2))
		draw.ApproxBiLinear.Scale(sheet, rect, img, b, draw.Src, nil)
		caption.Dot = fixed.P(x+3, y+h+17)
		caption.DrawString(fmt.Sprintf("#%02d  %v", i+1, samples[i].Indices))
	}
	var out bytes.Buffer
	if err := png.Encode(&out, sheet); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
