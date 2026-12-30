package state

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/jpeg"
	_ "image/png" // register PNG decoder for background/avatar decoding
	"math"
	"strings"
)

// dataURI builds a base64 data URI.
func dataURI(mime string, data []byte) string {
	if mime == "" {
		mime = "application/octet-stream"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// detectImageMime returns a content type for known image bytes.
func detectImageMime(data []byte) string {
	if len(data) >= 3 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}
	if len(data) >= 8 && bytes.Equal(data[:8], []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}) {
		return "image/png"
	}
	if len(data) >= 4 && bytes.Equal(data[:4], []byte("GIF8")) {
		return "image/gif"
	}
	if len(data) >= 12 && bytes.Equal(data[0:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return "image/webp"
	}
	if len(data) >= 5 && strings.HasPrefix(strings.ToLower(string(data[:5])), "<svg") {
		return "image/svg+xml"
	}
	return "application/octet-stream"
}

// resizeToWidth downscales src with bilinear sampling when wider than maxW.
func resizeToWidth(src image.Image, maxW int) image.Image {
	if maxW <= 0 {
		return src
	}
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 || w <= maxW {
		return src
	}
	nw := maxW
	nh := int(math.Round(float64(h) * float64(nw) / float64(w)))
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	scaleX := float64(w) / float64(nw)
	scaleY := float64(h) / float64(nh)
	for y := 0; y < nh; y++ {
		sy := (float64(y)+0.5)*scaleY - 0.5
		if sy < 0 {
			sy = 0
		}
		if sy > float64(h-1) {
			sy = float64(h - 1)
		}
		y0 := int(math.Floor(sy))
		y1 := y0 + 1
		if y1 >= h {
			y1 = h - 1
		}
		fy := sy - float64(y0)
		for x := 0; x < nw; x++ {
			sx := (float64(x)+0.5)*scaleX - 0.5
			if sx < 0 {
				sx = 0
			}
			if sx > float64(w-1) {
				sx = float64(w - 1)
			}
			x0 := int(math.Floor(sx))
			x1 := x0 + 1
			if x1 >= w {
				x1 = w - 1
			}
			fx := sx - float64(x0)

			r00, g00, b00, a00 := src.At(b.Min.X+x0, b.Min.Y+y0).RGBA()
			r10, g10, b10, a10 := src.At(b.Min.X+x1, b.Min.Y+y0).RGBA()
			r01, g01, b01, a01 := src.At(b.Min.X+x0, b.Min.Y+y1).RGBA()
			r11, g11, b11, a11 := src.At(b.Min.X+x1, b.Min.Y+y1).RGBA()

			lerp := func(v00, v10, v01, v11 uint32) uint8 {
				top := float64(v00)*(1-fx) + float64(v10)*fx
				bot := float64(v01)*(1-fx) + float64(v11)*fx
				mix := top*(1-fy) + bot*fy
				return uint8(math.Round(mix / 257.0))
			}
			off := dst.PixOffset(x, y)
			dst.Pix[off+0] = lerp(r00, r10, r01, r11)
			dst.Pix[off+1] = lerp(g00, g10, g01, g11)
			dst.Pix[off+2] = lerp(b00, b10, b01, b11)
			dst.Pix[off+3] = lerp(a00, a10, a01, a11)
		}
	}
	return dst
}

// makePreviewJPEG decodes data and returns a downscaled JPEG preview suitable
// for embedding in the screenshot HTML. When decoding fails it returns the
// original bytes and detected mime.
func makePreviewJPEG(data []byte, maxWidth int, quality int) (out []byte, mime string, ok bool) {
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return data, detectImageMime(data), false
	}
	if quality <= 0 {
		quality = 82
	}
	resized := resizeToWidth(src, maxWidth)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, resized, &jpeg.Options{Quality: quality}); err != nil {
		return data, detectImageMime(data), false
	}
	return buf.Bytes(), "image/jpeg", true
}

// stripDataURL returns the payload bytes of a data: URL (or the input bytes
// unchanged when it is not a data URL).
func stripDataURL(s string) (data []byte, mime string, err error) {
	if !strings.HasPrefix(s, "data:") {
		return []byte(s), "", nil
	}
	comma := strings.Index(s, ",")
	if comma < 0 {
		return nil, "", errBadDataURL
	}
	meta := s[5:comma]
	mime = meta
	if idx := strings.Index(meta, ";"); idx >= 0 {
		mime = meta[:idx]
	}
	payload := s[comma+1:]
	if strings.Contains(meta, ";base64") {
		raw, derr := base64.StdEncoding.DecodeString(payload)
		if derr != nil {
			return nil, "", derr
		}
		return raw, mime, nil
	}
	return []byte(payload), mime, nil
}

type dataURLError string

func (e dataURLError) Error() string { return string(e) }

const errBadDataURL = dataURLError("state: malformed data URL")
