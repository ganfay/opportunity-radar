package picture

import (
	"bytes"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func pngOf(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			m.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestShrink(t *testing.T) {
	for _, c := range [][4]int{{2000, 500, 1000, 250}, {300, 3000, 100, 1000}, {40, 30, 40, 30}, {3000, 1, 1000, 1}} {
		out, w, h, err := Shrink(pngOf(t, c[0], c[1], color.NRGBA{200, 30, 30, 255}))
		if err != nil || w != c[2] || h != c[3] {
			t.Fatalf("%v: %dx%d %v", c, w, h, err)
		}
		m, err := jpeg.Decode(bytes.NewReader(out))
		if err != nil || m.Bounds().Dx() != w {
			t.Fatalf("%v: not the JPEG we promised: %v", c, err)
		}
		if r, g, _, _ := m.At(w/2, h/2).RGBA(); r>>8 < 185 || g>>8 > 50 {
			t.Errorf("%v: colour changed: %d %d", c, r>>8, g>>8)
		}
	}
	out, _, _, err := Shrink(pngOf(t, 10, 10, color.NRGBA{0, 0, 0, 0}))
	if err != nil {
		t.Fatal(err)
	}
	m, _ := jpeg.Decode(bytes.NewReader(out))
	if r, _, _, _ := m.At(5, 5).RGBA(); r>>8 < 250 {
		t.Error("transparent became dark, want white")
	}
}

func TestShrinkRefuses(t *testing.T) {
	bomb := pngOf(t, 1, 1, color.White) // claims 60000x60000
	copy(bomb[16:24], []byte{0, 0, 0xEA, 0x60, 0, 0, 0xEA, 0x60})
	crc := crc32.ChecksumIEEE(bomb[12:29])
	copy(bomb[29:33], []byte{byte(crc >> 24), byte(crc >> 16), byte(crc >> 8), byte(crc)})
	for name, data := range map[string][]byte{
		"empty": nil, "html": []byte("<html><script>alert(1)</script>"),
		"svg": []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), "bomb": bomb, "cut": pngOf(t, 50, 50, color.Black)[:60],
	} {
		if _, _, _, err := Shrink(data); !errors.Is(err, ErrNotPicture) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
