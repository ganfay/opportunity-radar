// Package picture turns a downloaded file into a small, safe JPEG.
//
// Re-encoding does three jobs: the browser only ever gets a real JPEG (not HTML or SVG
// with a script), camera metadata such as GPS is dropped, and the database stays small.
package picture

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"sync"
)

const (
	MaxBytes  = 12 << 20
	maxPixels = 20_000_000 // a small file can unpack into gigabytes
	maxSide   = 1000
	quality   = 82
)

// ErrNotPicture: the bytes are not a PNG, JPEG or GIF we can use.
var ErrNotPicture = errors.New("not a usable picture")

// one: an unpacked picture can take 200 MB, so they are never unpacked in parallel.
var one sync.Mutex

// Shrink decodes data and returns a JPEG with the longer side at most 1000 px.
func Shrink(data []byte) (out []byte, w, h int, err error) {
	if len(data) > MaxBytes {
		return nil, 0, 0, fmt.Errorf("%w: too big", ErrNotPicture)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: %v", ErrNotPicture, err)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > maxPixels/cfg.Height {
		return nil, 0, 0, fmt.Errorf("%w: %dx%d", ErrNotPicture, cfg.Width, cfg.Height)
	}
	one.Lock()
	defer one.Unlock()
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%w: %v", ErrNotPicture, err)
	}
	b := src.Bounds()
	// JPEG has no transparency: put the picture on white.
	flat := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(flat, flat.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	draw.Draw(flat, flat.Bounds(), src, b.Min, draw.Over)
	small := shrink(flat, maxSide)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, small, &jpeg.Options{Quality: quality}); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), small.Rect.Dx(), small.Rect.Dy(), nil
}

// shrink averages source pixels per target pixel (box filter): good for making text smaller.
func shrink(src *image.RGBA, side int) *image.RGBA {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	if max(sw, sh) <= side {
		return src
	}
	w, h := side, max(1, sh*side/sw)
	if sh > sw {
		w, h = max(1, sw*side/sh), side
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := y*sh/h, max(y*sh/h+1, (y+1)*sh/h)
		for x := range w {
			x0, x1 := x*sw/w, max(x*sw/w+1, (x+1)*sw/w)
			var r, g, b, n int
			for yy := y0; yy < y1; yy++ {
				row := src.Pix[yy*src.Stride+x0*4 : yy*src.Stride+x1*4]
				for i := 0; i < len(row); i += 4 {
					r, g, b, n = r+int(row[i]), g+int(row[i+1]), b+int(row[i+2]), n+1
				}
			}
			i := dst.PixOffset(x, y)
			dst.Pix[i], dst.Pix[i+1], dst.Pix[i+2], dst.Pix[i+3] = uint8(r/n), uint8(g/n), uint8(b/n), 255
		}
	}
	return dst
}
