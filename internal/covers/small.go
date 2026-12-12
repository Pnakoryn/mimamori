// SPDX-License-Identifier: GPL-3.0-or-later

package covers

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	_ "image/gif" // the GIF decoder for image.Decode; webp has none in the standard library
	"image/jpeg"
	_ "image/png" // the PNG decoder for image.Decode
	"os"
	"path/filepath"
	"strings"
)

// The box a small cover fits in: twice the 40×56 thumbnail of the dashboard's lists.
const (
	SmallW = 80
	SmallH = 112
	// maxPixels bounds the image Small decodes: a 2 MiB PNG can claim a huge size.
	maxPixels = 4096 * 4096
)

// errNoSmall: the cover needs no small version (it fits the box already) or cannot have one.
var errNoSmall = errors.New("covers: no small version")

// smallName is the file name of the small version of the cover file. It starts with the
// series ID and a dot, so fetchOne removes it along with a replaced cover.
func smallName(file string) string {
	return strings.TrimSuffix(file, filepath.Ext(file)) + ".small.jpg"
}

// Small returns the file name under dir of a version of the cover file that fits SmallW×SmallH,
// a JPEG made on the first call and kept next to it. It returns file itself when the cover
// fits the box already or cannot be decoded (webp), so the caller always has an image to serve.
func Small(dir, file string) (string, error) {
	if !SafeName(file) {
		return "", errors.New("covers: unsafe file name")
	}
	name := smallName(file)
	src, small := filepath.Join(dir, file), filepath.Join(dir, name)
	si, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if ti, err := os.Stat(small); err == nil && !ti.ModTime().Before(si.ModTime()) {
		return name, nil
	}
	b, err := makeSmall(src)
	if errors.Is(err, errNoSmall) {
		return file, nil
	}
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".cover-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }() // no-op after the rename
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Chmod(tmp.Name(), 0o644) //nolint:gosec // covers are public images
	}
	if err == nil {
		err = os.Rename(tmp.Name(), small)
	}
	if err != nil {
		return "", err
	}
	return name, nil
}

// makeSmall decodes the image at path and encodes it shrunk to fit SmallW×SmallH as a JPEG.
func makeSmall(path string) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // path is dir plus a SafeName
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	cfg, _, err := image.DecodeConfig(f)
	if err != nil || cfg.Width*cfg.Height > maxPixels || (cfg.Width <= SmallW && cfg.Height <= SmallH) {
		return nil, errNoSmall
	}
	if _, err := f.Seek(0, 0); err != nil {
		return nil, err
	}
	img, _, err := image.Decode(f)
	if err != nil {
		return nil, errNoSmall
	}
	w, h := fit(cfg.Width, cfg.Height)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, shrink(img, w, h), &jpeg.Options{Quality: 85}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// fit is the size of a w×h image scaled down to fit SmallW×SmallH, aspect ratio kept.
func fit(w, h int) (int, int) {
	if w*SmallH > h*SmallW { // wider than the box: the width limits
		return SmallW, max(1, (h*SmallW+w/2)/w)
	}
	return max(1, (w*SmallH+h/2)/h), SmallH
}

// shrink scales src down to w×h by averaging the source pixels under each target pixel.
func shrink(src image.Image, w, h int) *image.RGBA64 {
	b := src.Bounds()
	sw, sh := b.Dx(), b.Dy()
	dst := image.NewRGBA64(image.Rect(0, 0, w, h))
	for y := range h {
		y0, y1 := b.Min.Y+y*sh/h, b.Min.Y+max((y+1)*sh/h, y*sh/h+1)
		for x := range w {
			x0, x1 := b.Min.X+x*sw/w, b.Min.X+max((x+1)*sw/w, x*sw/w+1)
			var r, g, bl, a, n uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					r, g, bl, a, n = r+uint64(cr), g+uint64(cg), bl+uint64(cb), a+uint64(ca), n+1
				}
			}
			dst.SetRGBA64(x, y, color.RGBA64{R: uint16(r / n), G: uint16(g / n), B: uint16(bl / n), A: uint16(a / n)}) //nolint:gosec // averages of uint16 values
		}
	}
	return dst
}
