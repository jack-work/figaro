package tool

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"image/png"

	_ "image/gif"

	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

type ImageLimits struct {
	MaxDim    int
	MaxBase64 int
	MaxPixels int
}

const (
	DefaultMaxImageDim    = 1568
	DefaultMaxSendDim     = 2000
	DefaultMaxImagePixels = 64 << 20
	ProviderImageCeiling  = 3500 << 10
	minUsefulImageBytes   = 8 << 10
)

func DefaultImageLimits() ImageLimits {
	return ImageLimits{
		MaxDim:    DefaultMaxImageDim,
		MaxBase64: ProviderImageCeiling,
		MaxPixels: DefaultMaxImagePixels,
	}
}

func (l ImageLimits) withDefaults() ImageLimits {
	d := DefaultImageLimits()
	if l.MaxDim <= 0 {
		l.MaxDim = d.MaxDim
	}
	if l.MaxBase64 <= 0 {
		l.MaxBase64 = d.MaxBase64
	}
	if l.MaxPixels <= 0 {
		l.MaxPixels = d.MaxPixels
	}
	return l
}

type FittedImage struct {
	Data     string
	MimeType string
	OrigW    int
	OrigH    int
	W        int
	H        int
	Resized  bool
	Recoded  bool
}

func (f FittedImage) Scale() float64 {
	if f.W == 0 || !f.Resized {
		return 1
	}
	return float64(f.OrigW) / float64(f.W)
}

func (f FittedImage) Note() string {
	switch {
	case f.Resized && f.Recoded:
		return fmt.Sprintf(
			"[Image: original %dx%d, sent as %s at %dx%d. Multiply coordinates by %.2f to map to the original.]",
			f.OrigW, f.OrigH, f.MimeType, f.W, f.H, f.Scale())
	case f.Resized:
		return fmt.Sprintf(
			"[Image: original %dx%d, sent at %dx%d. Multiply coordinates by %.2f to map to the original.]",
			f.OrigW, f.OrigH, f.W, f.H, f.Scale())
	case f.Recoded:
		return fmt.Sprintf("[Image: %dx%d, re-encoded as %s.]", f.W, f.H, f.MimeType)
	}
	return ""
}

type ErrImageUnfittable struct {
	W, H  int
	Limit int
}

func (e ErrImageUnfittable) Error() string {
	if e.W == 0 && e.H == 0 {
		return fmt.Sprintf("no legible image fits under %s", FormatSize(e.Limit))
	}
	return fmt.Sprintf("image %dx%d cannot be encoded under %s", e.W, e.H, FormatSize(e.Limit))
}

func FitImage(raw []byte, mime string, lim ImageLimits) (FittedImage, error) {
	lim = lim.withDefaults()
	if lim.MaxBase64 < minUsefulImageBytes {
		return FittedImage{}, ErrImageUnfittable{Limit: lim.MaxBase64}
	}

	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return FittedImage{}, fmt.Errorf("decode image header: %w", err)
	}
	if cfg.Width <= 0 || cfg.Height <= 0 {
		return FittedImage{}, fmt.Errorf("image has no extent (%dx%d)", cfg.Width, cfg.Height)
	}
	if px := int64(cfg.Width) * int64(cfg.Height); px > int64(lim.MaxPixels) {
		return FittedImage{}, fmt.Errorf(
			"image %dx%d exceeds the %d-pixel decode limit", cfg.Width, cfg.Height, lim.MaxPixels)
	}

	fits := inlineableFormat(format) && base64.StdEncoding.EncodedLen(len(raw)) <= lim.MaxBase64
	if fits && cfg.Width <= lim.MaxDim && cfg.Height <= lim.MaxDim {
		return passthrough(raw, cfg, format, mime), nil
	}

	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return FittedImage{}, fmt.Errorf("decode image: %w", err)
	}
	origW, origH := src.Bounds().Dx(), src.Bounds().Dy()
	lossy := format == "jpeg"

	w, h := fitWithin(origW, origH, lim.MaxDim)
	for {
		scaled := scaleTo(src, w, h)
		if data, mt, ok := encodeUnder(scaled, lim.MaxBase64, lossy); ok {
			fitted := FittedImage{
				Data:     data,
				MimeType: mt,
				OrigW:    origW, OrigH: origH,
				W: w, H: h,
				Resized: w != origW || h != origH,
				Recoded: mt != canonicalMIME(format, mime),
			}
			cheaperToPassThrough := fits && len(fitted.Data) >= base64.StdEncoding.EncodedLen(len(raw))
			if cheaperToPassThrough && withinDim(cfg.Width, cfg.Height, DefaultMaxSendDim) {
				return passthrough(raw, cfg, format, mime), nil
			}
			return fitted, nil
		}
		nw, nh := shrink(w, h)
		if nw == w && nh == h {
			break
		}
		w, h = nw, nh
	}
	return FittedImage{}, ErrImageUnfittable{W: origW, H: origH, Limit: lim.MaxBase64}
}

func withinDim(w, h, limit int) bool { return w <= limit && h <= limit }

func passthrough(raw []byte, cfg image.Config, format, mime string) FittedImage {
	return FittedImage{
		Data:     base64.StdEncoding.EncodeToString(raw),
		MimeType: canonicalMIME(format, mime),
		OrigW:    cfg.Width, OrigH: cfg.Height,
		W: cfg.Width, H: cfg.Height,
	}
}

func encodeUnder(img image.Image, limit int, lossy bool) (data, mime string, ok bool) {
	tryPNG := func() (string, string, bool) {
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return "", "", false
		}
		if base64.StdEncoding.EncodedLen(buf.Len()) > limit {
			return "", "", false
		}
		return base64.StdEncoding.EncodeToString(buf.Bytes()), "image/png", true
	}
	tryJPEG := func() (string, string, bool) {
		flat := flattenAlpha(img)
		var buf bytes.Buffer
		for _, q := range []int{85, 70, 55, 40} {
			buf.Reset()
			if err := jpeg.Encode(&buf, flat, &jpeg.Options{Quality: q}); err != nil {
				continue
			}
			if base64.StdEncoding.EncodedLen(buf.Len()) <= limit {
				return base64.StdEncoding.EncodeToString(buf.Bytes()), "image/jpeg", true
			}
		}
		return "", "", false
	}

	first, second := tryPNG, tryJPEG
	if lossy {
		first, second = tryJPEG, tryPNG
	}
	if d, m, ok := first(); ok {
		return d, m, true
	}
	return second()
}

func flattenAlpha(img image.Image) image.Image {
	if op, ok := img.(interface{ Opaque() bool }); ok && op.Opaque() {
		return img
	}
	b := img.Bounds()
	out := image.NewRGBA(b)
	draw.Draw(out, b, &image.Uniform{C: color.White}, image.Point{}, draw.Src)
	draw.Draw(out, b, img, b.Min, draw.Over)
	return out
}

func scaleTo(src image.Image, w, h int) image.Image {
	b := src.Bounds()
	if b.Dx() == w && b.Dy() == h {
		return src
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	xdraw.CatmullRom.Scale(dst, dst.Bounds(), src, b, xdraw.Over, nil)
	return dst
}

func fitWithin(w, h, max int) (int, int) {
	if w <= max && h <= max {
		return w, h
	}
	if w >= h {
		return max, maxInt(1, int(float64(h)*float64(max)/float64(w)+0.5))
	}
	return maxInt(1, int(float64(w)*float64(max)/float64(h)+0.5)), max
}

func shrink(w, h int) (int, int) {
	nw, nh := maxInt(1, w*3/4), maxInt(1, h*3/4)
	if nw == w && nh == h {
		return w, h
	}
	return nw, nh
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func inlineableFormat(format string) bool {
	switch format {
	case "png", "jpeg", "gif", "webp":
		return true
	}
	return false
}

func canonicalMIME(format, fallback string) string {
	switch format {
	case "png":
		return "image/png"
	case "jpeg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	}
	return fallback
}

func FitSendable(data, mime string, lim ImageLimits) (fitted FittedImage, changed, ok bool) {
	lim = lim.withDefaults()
	raw, err := base64.StdEncoding.DecodeString(data)
	if err != nil {
		return FittedImage{}, false, true
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return FittedImage{}, false, true
	}
	if withinDim(cfg.Width, cfg.Height, DefaultMaxSendDim) &&
		base64.StdEncoding.EncodedLen(len(raw)) <= lim.MaxBase64 {
		return FittedImage{}, false, true
	}
	f, err := FitImage(raw, mime, lim)
	if err != nil {
		return FittedImage{}, true, false
	}
	return f, true, true
}
