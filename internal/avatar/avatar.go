// Package avatar turns an uploaded picture into the one Hagane stores and
// serves: a 256x256 PNG, cropped to the middle square. Decoding a new
// image, rather than keeping the upload, drops its metadata (EXIF, GPS)
// and anything else riding in the file, so what is served is only pixels.
package avatar

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"image"
	_ "image/gif"  // registered decoders: the first frame of a GIF
	_ "image/jpeg" //
	"image/png"
	"io"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp" //
)

const (
	// Size is the stored picture's width and height.
	Size = 256
	// MaxUpload is the most bytes read from an upload.
	MaxUpload = 5 << 20
	// MaxSide and MaxPixels bound an upload's dimensions, checked from its
	// header before it is decoded, so a small file can't claim a huge image.
	MaxSide   = 8192
	MaxPixels = 40_000_000
	minSide   = 16
)

var (
	// ErrTooLarge: over MaxUpload bytes, or over MaxSide or MaxPixels.
	ErrTooLarge = errors.New("avatar: image too large")
	// ErrInvalid: not a PNG, JPEG, GIF or WebP that decodes, or under 16 pixels on a side.
	ErrInvalid = errors.New("avatar: not a usable image")
)

// Process reads an upload and returns the PNG to store and its SHA-256 in hex.
func Process(r io.Reader) (pngBytes []byte, hash string, err error) {
	data, err := io.ReadAll(io.LimitReader(r, MaxUpload+1))
	if err != nil {
		return nil, "", err
	}
	if len(data) > MaxUpload {
		return nil, "", ErrTooLarge
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", ErrInvalid
	}
	if cfg.Width > MaxSide || cfg.Height > MaxSide || cfg.Width*cfg.Height > MaxPixels {
		return nil, "", ErrTooLarge
	}
	if cfg.Width < minSide || cfg.Height < minSide {
		return nil, "", ErrInvalid
	}
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, "", ErrInvalid
	}
	b := src.Bounds()
	side := min(b.Dx(), b.Dy())
	crop := image.Rect(0, 0, side, side).Add(image.Pt(b.Min.X+(b.Dx()-side)/2, b.Min.Y+(b.Dy()-side)/2))
	dst := image.NewNRGBA(image.Rect(0, 0, Size, Size))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, crop, draw.Src, nil)
	var out bytes.Buffer
	if err := (&png.Encoder{CompressionLevel: png.BestCompression}).Encode(&out, dst); err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(out.Bytes())
	return out.Bytes(), hex.EncodeToString(sum[:]), nil
}
