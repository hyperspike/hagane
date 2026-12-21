package avatar_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/hyperspike/hagane/internal/avatar"
)

func picture(w, h int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.Set(x, y, color.NRGBA{uint8(x), uint8(y), 200, 255})
		}
	}
	return img
}

func TestProcess(t *testing.T) {
	var p, j, g bytes.Buffer
	_ = png.Encode(&p, picture(640, 480))
	_ = jpeg.Encode(&j, picture(300, 900), nil)
	_ = gif.Encode(&g, picture(64, 64), nil)
	for name, in := range map[string][]byte{"png": p.Bytes(), "jpeg": j.Bytes(), "gif": g.Bytes()} {
		out, hash, err := avatar.Process(bytes.NewReader(in))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		img, format, err := image.Decode(bytes.NewReader(out))
		if err != nil || format != "png" || img.Bounds() != image.Rect(0, 0, avatar.Size, avatar.Size) || len(hash) != 64 {
			t.Fatalf("%s: %s %v %v", name, format, img.Bounds(), err)
		}
		if len(out) > 512<<10 {
			t.Errorf("%s: %d bytes", name, len(out))
		}
	}
	// The same upload gives the same picture, so its hash can version its URL.
	a, ha, _ := avatar.Process(bytes.NewReader(p.Bytes()))
	b, hb, _ := avatar.Process(bytes.NewReader(p.Bytes()))
	if ha != hb || !bytes.Equal(a, b) {
		t.Error("not deterministic")
	}
}

func TestProcessRefuses(t *testing.T) {
	var tiny bytes.Buffer
	_ = png.Encode(&tiny, picture(8, 8))
	// A PNG header that claims 100000x100000: refused before decoding.
	var big bytes.Buffer
	_ = png.Encode(&big, picture(16, 16))
	claim := big.Bytes()
	copy(claim[16:24], []byte{0, 1, 0x86, 0xa0, 0, 1, 0x86, 0xa0})
	binary.BigEndian.PutUint32(claim[29:33], crc32.ChecksumIEEE(claim[12:29])) // IHDR's CRC
	for name, c := range map[string]struct {
		in   []byte
		want error
	}{
		"text":      {[]byte("<svg xmlns='http://www.w3.org/2000/svg'/>"), avatar.ErrInvalid},
		"tiny":      {tiny.Bytes(), avatar.ErrInvalid},
		"claims":    {claim, avatar.ErrTooLarge},
		"too bytes": {make([]byte, avatar.MaxUpload+1), avatar.ErrTooLarge},
	} {
		if _, _, err := avatar.Process(bytes.NewReader(c.in)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}
