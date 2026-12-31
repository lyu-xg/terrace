package driver

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"image"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/lyu-xg/terrace/internal/model"
	"golang.org/x/image/draw"
	"golang.org/x/image/riff"
	"golang.org/x/image/vp8"
	"golang.org/x/image/vp8l"
	_ "golang.org/x/image/webp"
)

const (
	inlineEncodedBudget = 25 << 20 // Leave room for text and framing below the ACP limit.
	inlineImageBudget   = 2 << 20
	inlineMaxEdge       = 2048
	inlineFileLimit     = 64 << 20
	inlinePixelLimit    = 50_000_000
	inlineEdgeLimit     = 16384
)

type inlineImage struct {
	mime string
	data []byte
}

// inlineMedia works on one prompt at a time. Each JSON image is padded
// independently, so divide whole Base64 quartets among remaining images.
func inlineMedia(req model.TurnRequest, remaining int) (string, []inlineImage) {
	count := 0
	for _, att := range req.Attachments {
		if att.IsImage {
			count++
		}
	}
	if count == 0 {
		return req.Instruction(), nil
	}
	var text strings.Builder
	text.WriteString(req.Instruction())
	var images []inlineImage
	for _, att := range req.Attachments {
		if !att.IsImage {
			continue
		}
		limit := min(inlineImageBudget, remaining/4/count*3)
		count--
		// The supervisor encodes inline images before entering the namespace.
		// Preserve guest paths for CLIs that open the attachment themselves.
		if s := req.Sandbox; s != nil && s.AttachmentDir != "" && filepath.IsLocal(att.ID) && filepath.Base(att.ID) == att.ID {
			att.FilePath = filepath.Join(s.AttachmentDir, att.ID)
		}
		img, reason := prepareInlineImage(att, limit)
		if reason != "" {
			// Never include OS errors: they can contain the host path.
			name := att.Filename
			if name == "" {
				name = att.FilePath
			}
			name = filepath.Base(strings.ReplaceAll(name, `\`, "/"))
			fmt.Fprintf(&text, "\n[Skipped inline image %q: %s.]", name, reason)
			continue
		}
		remaining -= base64.StdEncoding.EncodedLen(len(img.data))
		images = append(images, img)
	}
	return text.String(), images
}

func prepareInlineImage(att model.Attachment, limit int) (inlineImage, string) {
	const overBudget = "image exceeds the inline size budget"
	if limit <= 0 {
		return inlineImage{}, overBudget
	}
	switch att.MimeType {
	case "image/jpeg", "image/png", "image/gif", "image/webp":
	default:
		return inlineImage{}, "unsupported image format"
	}
	data, reason := readInlineImage(att.FilePath)
	if reason != "" {
		return inlineImage{}, reason
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || "image/"+format != att.MimeType {
		return inlineImage{}, "invalid image format"
	}
	edge := max(cfg.Width, cfg.Height)
	if min(cfg.Width, cfg.Height) <= 0 || edge > inlineEdgeLimit || cfg.Width*cfg.Height > inlinePixelLimit {
		return inlineImage{}, "unsafe image dimensions"
	}
	if format == "webp" && !validWebPFrame(data, cfg) {
		return inlineImage{}, "invalid or unsupported WebP frame"
	}
	// Validate even small images: a truncated file can have a valid header.
	src, _, err := image.Decode(bytes.NewReader(data))
	if err != nil || src.Bounds().Empty() {
		return inlineImage{}, "cannot decode image"
	}
	orientation := 1
	if format == "jpeg" {
		orientation = jpegOrientation(data)
	}
	if len(data) <= limit && edge <= inlineMaxEdge && orientation == 1 {
		return inlineImage{att.MimeType, data}, ""
	}
	var buf bytes.Buffer
	for _, size := range []int{inlineMaxEdge, 1536, 1024} {
		if size != inlineMaxEdge && edge <= size {
			continue // Already tried this resolution at every quality.
		}
		preview := inlinePreview(src, size, orientation)
		for _, quality := range []int{85, 75, 65, 60} {
			if size != inlineMaxEdge && quality == 85 {
				continue
			}
			buf.Reset()
			if err := jpeg.Encode(&buf, preview, &jpeg.Options{Quality: quality}); err != nil {
				return inlineImage{}, "cannot encode preview"
			}
			if buf.Len() <= limit {
				return inlineImage{"image/jpeg", buf.Bytes()}, ""
			}
		}
	}
	return inlineImage{}, overBudget
}

func readInlineImage(path string) ([]byte, string) {
	const unreadable = "cannot read image"
	f, err := os.Open(path)
	if err != nil {
		return nil, unreadable
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, unreadable
	}
	if info.Size() > inlineFileLimit {
		return nil, "image file too large"
	}
	data := make([]byte, info.Size())
	if _, err := io.ReadFull(f, data); err != nil {
		return nil, unreadable
	}
	return data, ""
}

// For extended WebP, DecodeConfig returns the VP8X canvas. The decoder
// allocates from a separate frame header, which must agree with it.
func validWebPFrame(data []byte, cfg image.Config) bool {
	_, r, err := riff.NewReader(bytes.NewReader(data))
	if err != nil {
		return false
	}
	for {
		id, size, chunk, err := r.Next()
		if err != nil || uint64(size) > uint64(len(data)) {
			return false
		}
		switch string(id[:]) {
		case "VP8 ":
			d := vp8.NewDecoder()
			d.Init(chunk, int(size))
			frame, err := d.DecodeFrameHeader()
			return err == nil && frame.Width == cfg.Width && frame.Height == cfg.Height
		case "VP8L":
			frame, err := vp8l.DecodeConfig(chunk)
			return err == nil && frame.Width == cfg.Width && frame.Height == cfg.Height
		}
	}
}

func inlinePreview(src image.Image, size, orientation int) *image.RGBA {
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if edge := max(w, h); edge > size {
		w, h = max(1, (w*size+edge/2)/edge), max(1, (h*size+edge/2)/edge)
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.Draw(dst, dst.Bounds(), image.White, image.Point{}, draw.Src)
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Over, nil)
	if orientation == 1 {
		return dst
	}
	// Rotate only the bounded preview, avoiding a full-size second bitmap.
	bounds := dst.Bounds()
	if orientation >= 5 {
		bounds = image.Rect(0, 0, h, w)
	}
	out := image.NewRGBA(bounds)
	for y := range h {
		for x := range w {
			u, v := x, y
			switch orientation {
			case 2:
				u = w - 1 - x
			case 3:
				u, v = w-1-x, h-1-y
			case 4:
				v = h - 1 - y
			case 5:
				u, v = y, x
			case 6:
				u, v = h-1-y, x
			case 7:
				u, v = h-1-y, w-1-x
			case 8:
				u, v = y, w-1-x
			}
			out.SetRGBA(u, v, dst.RGBAAt(x, y))
		}
	}
	return out
}

// jpegOrientation scans length-delimited segments up to the first scan.
// Missing or malformed metadata leaves the image in its original orientation.
func jpegOrientation(data []byte) int {
	if !bytes.HasPrefix(data, []byte{0xff, 0xd8}) {
		return 1
	}
	data = data[2:]
	for len(data) >= 4 && data[0] == 0xff {
		if data[1] == 0xff {
			data = data[1:]
			continue
		}
		marker := data[1]
		n := int(binary.BigEndian.Uint16(data[2:4]))
		if marker == 0xda || marker == 0xd9 || n < 2 || n > len(data)-2 {
			break
		}
		segment := data[4 : 2+n]
		if marker == 0xe1 && bytes.HasPrefix(segment, []byte("Exif\x00\x00")) {
			return exifOrientation(segment[6:])
		}
		data = data[2+n:]
	}
	return 1
}

func exifOrientation(tiff []byte) int {
	if len(tiff) < 8 {
		return 1
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "MM":
		order = binary.BigEndian
	case "II":
		order = binary.LittleEndian
	default:
		return 1
	}
	offset := order.Uint32(tiff[4:])
	if order.Uint16(tiff[2:]) != 42 || offset < 8 || offset > uint32(len(tiff)-2) {
		return 1
	}
	dir := tiff[offset:]
	count := int(order.Uint16(dir))
	dir = dir[2:]
	for ; count > 0 && len(dir) >= 12; count-- {
		if order.Uint16(dir) == 0x0112 && order.Uint16(dir[2:]) == 3 && order.Uint32(dir[4:]) == 1 {
			if v := order.Uint16(dir[8:]); v >= 1 && v <= 8 {
				return int(v)
			}
		}
		dir = dir[12:]
	}
	return 1
}
