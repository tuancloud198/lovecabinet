package users

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	_ "image/gif" // Pillow opens GIFs too
	"image/jpeg"
	_ "image/png"
	"math"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"

	"lovecabinet/api/internal/core"
)

// Profile pictures (users/avatars.py): any photo cropped to a centered square, stored privately in S3 as a
// 512 px JPEG under avatars/{user id}/. Only the user and their partner can load it.
const (
	avatarMaxMB = 30
	avatarSize  = 512
	// Pillow's MAX_IMAGE_PIXELS: above it Pillow warns about a decompression bomb, which the Python code
	// turns into an error.
	maxImagePixels = 89_478_485
)

const msgBadImage = "Chỉ hỗ trợ ảnh JPEG, PNG, WebP, HEIC/HEIF hợp lệ."

// SquareJPEG is square_jpeg: EXIF orientation applied, converted to RGB, center-cropped to a square and
// resized to 512×512 (Lanczos), re-encoded as JPEG quality 88 (no metadata such as GPS kept).
// HEIC/HEIF can't be decoded without cgo, so those get the "unsupported image" message.
func SquareJPEG(data []byte) ([]byte, error) {
	if len(data) > avatarMaxMB*1024*1024 {
		return nil, core.Invalid("Chọn ảnh tối đa 30 MB.")
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > maxImagePixels {
		return nil, core.Invalid(msgBadImage)
	}
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, core.Invalid(msgBadImage)
	}
	rgb := orient(toRGB(img), exifOrientation(data))
	out := fit(rgb, avatarSize)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: 88}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// toRGB is Pillow's convert('RGB'): the alpha channel is dropped, not composited (transparent pixels keep
// their own colour).
func toRGB(img image.Image) *image.RGBA {
	b := img.Bounds()
	out := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	switch src := img.(type) {
	case *image.NRGBA:
		for y := 0; y < b.Dy(); y++ {
			si := src.PixOffset(b.Min.X, b.Min.Y+y)
			di := out.PixOffset(0, y)
			for x := 0; x < b.Dx(); x++ {
				copy(out.Pix[di:di+3], src.Pix[si:si+3])
				out.Pix[di+3] = 0xff
				si, di = si+4, di+4
			}
		}
		return out
	case *image.YCbCr, *image.Gray, *image.RGBA:
		draw.Draw(out, out.Bounds(), img, b.Min, draw.Src)
		return out
	}
	for y := 0; y < b.Dy(); y++ {
		for x := 0; x < b.Dx(); x++ {
			c := color.NRGBA64Model.Convert(img.At(b.Min.X+x, b.Min.Y+y)).(color.NRGBA64)
			out.SetRGBA(x, y, color.RGBA{uint8(c.R >> 8), uint8(c.G >> 8), uint8(c.B >> 8), 0xff})
		}
	}
	return out
}

// lanczos is Pillow's LANCZOS filter (a = 3).
var lanczos = &draw.Kernel{Support: 3, At: func(t float64) float64 {
	if t < 0 {
		t = -t
	}
	if t >= 3 {
		return 0
	}
	if t == 0 {
		return 1
	}
	pt := math.Pi * t
	return 3 * math.Sin(pt) * math.Sin(pt/3) / (pt * pt)
}}

// fit is ImageOps.fit(image, (size, size), LANCZOS): crop the largest centered square, then resize.
func fit(img *image.RGBA, size int) *image.RGBA {
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	side := w
	if h < side {
		side = h
	}
	left, top := (w-side)/2, (h-side)/2
	out := image.NewRGBA(image.Rect(0, 0, size, size))
	lanczos.Scale(out, out.Bounds(), img, image.Rect(left, top, left+side, top+side), draw.Src, nil)
	return out
}

// orient is ImageOps.exif_transpose for EXIF orientations 2-8.
func orient(img *image.RGBA, orientation int) *image.RGBA {
	if orientation < 2 || orientation > 8 {
		return img
	}
	w, h := img.Bounds().Dx(), img.Bounds().Dy()
	ow, oh := w, h
	if orientation >= 5 {
		ow, oh = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, ow, oh))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			var nx, ny int
			switch orientation {
			case 2: // mirrored
				nx, ny = w-1-x, y
			case 3: // 180°
				nx, ny = w-1-x, h-1-y
			case 4: // flipped
				nx, ny = x, h-1-y
			case 5: // transpose
				nx, ny = y, x
			case 6: // rotate 90° clockwise
				nx, ny = h-1-y, x
			case 7: // transverse
				nx, ny = h-1-y, w-1-x
			case 8: // rotate 90° counter-clockwise
				nx, ny = y, w-1-x
			}
			si := img.PixOffset(x, y)
			di := out.PixOffset(nx, ny)
			copy(out.Pix[di:di+4], img.Pix[si:si+4])
		}
	}
	return out
}

// exifOrientation finds the EXIF Orientation tag (0x0112 in IFD0) in a JPEG (APP1 "Exif"), PNG (eXIf) or
// WebP (EXIF chunk); 1 when there is none.
func exifOrientation(data []byte) int {
	switch {
	case len(data) > 4 && data[0] == 0xFF && data[1] == 0xD8:
		i := 2
		for i+4 <= len(data) {
			if data[i] != 0xFF {
				return 1
			}
			marker := data[i+1]
			if marker == 0xD8 || (marker >= 0xD0 && marker <= 0xD7) || marker == 0x01 || marker == 0xFF {
				i += 2
				if marker == 0xFF {
					i--
				}
				continue
			}
			if marker == 0xDA || marker == 0xD9 {
				return 1
			}
			size := int(binary.BigEndian.Uint16(data[i+2:]))
			if size < 2 || i+2+size > len(data) {
				return 1
			}
			seg := data[i+4 : i+2+size]
			if marker == 0xE1 && len(seg) > 6 && string(seg[:6]) == "Exif\x00\x00" {
				return tiffOrientation(seg[6:])
			}
			i += 2 + size
		}
	case len(data) > 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n":
		i := 8
		for i+8 <= len(data) {
			n := int(binary.BigEndian.Uint32(data[i:]))
			typ := string(data[i+4 : i+8])
			if n < 0 || i+8+n > len(data) {
				return 1
			}
			if typ == "eXIf" {
				return tiffOrientation(data[i+8 : i+8+n])
			}
			if typ == "IDAT" || typ == "IEND" {
				return 1
			}
			i += 12 + n
		}
	case len(data) > 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP":
		i := 12
		for i+8 <= len(data) {
			typ := string(data[i : i+4])
			n := int(binary.LittleEndian.Uint32(data[i+4:]))
			if n < 0 || i+8+n > len(data) {
				return 1
			}
			if typ == "EXIF" {
				chunk := data[i+8 : i+8+n]
				if len(chunk) > 6 && string(chunk[:6]) == "Exif\x00\x00" {
					chunk = chunk[6:]
				}
				return tiffOrientation(chunk)
			}
			i += 8 + n + n%2
		}
	}
	return 1
}

func tiffOrientation(t []byte) int {
	if len(t) < 8 {
		return 1
	}
	var bo binary.ByteOrder
	switch string(t[:2]) {
	case "II":
		bo = binary.LittleEndian
	case "MM":
		bo = binary.BigEndian
	default:
		return 1
	}
	off := int(bo.Uint32(t[4:]))
	if off < 0 || off+2 > len(t) {
		return 1
	}
	count := int(bo.Uint16(t[off:]))
	for k := 0; k < count; k++ {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			return 1
		}
		if bo.Uint16(t[e:]) == 0x0112 {
			typ := bo.Uint16(t[e+2:])
			var v int
			switch typ {
			case 3: // SHORT
				v = int(bo.Uint16(t[e+8:]))
			case 4: // LONG
				v = int(bo.Uint32(t[e+8:]))
			default:
				return 1
			}
			return v
		}
	}
	return 1
}
