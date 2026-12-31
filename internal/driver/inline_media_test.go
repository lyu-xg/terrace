package driver

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lyu-xg/terrace/internal/model"
)

func noiseImage(w, h int) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	rand.New(rand.NewSource(42)).Read(img.Pix)
	return img
}

func testPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, noiseImage(w, h)); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func testAttachment(t *testing.T, name, mime string, data []byte) model.Attachment {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return model.Attachment{Filename: name, FilePath: path, IsImage: true, MimeType: mime}
}

func checkPreview(t *testing.T, mime string, data []byte) image.Image {
	t.Helper()
	if mime != "image/jpeg" || len(data) > 2<<20 {
		t.Fatalf("unexpected preview: %s, %d bytes", mime, len(data))
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); max(b.Dx(), b.Dy()) > 2048 {
		t.Fatal(b)
	}
	return img
}

func TestInlineMediaLargeJPEGs(t *testing.T) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, noiseImage(2304, 2048), &jpeg.Options{Quality: 100}); err != nil {
		t.Fatal(err)
	}
	if buf.Len() <= 5<<20 || 6*buf.Len() <= 32<<20 {
		t.Fatalf("fixture too small: %d bytes", buf.Len())
	}
	original := sha256.Sum256(buf.Bytes())
	req := model.TurnRequest{Prompt: "Compare all six images."}
	for i := range 6 {
		req.Attachments = append(req.Attachments, testAttachment(t, fmt.Sprintf("%d.jpg", i), "image/jpeg", buf.Bytes()))
	}
	blocks := agyPrompt(req)
	if len(blocks) != 7 || blocks[0]["text"] != req.Prompt {
		t.Fatalf("got %d blocks, text %v", len(blocks), blocks[0]["text"])
	}
	total := 0
	for i, block := range blocks[1:] {
		data := block["data"].([]byte)
		checkPreview(t, asString(block["mimeType"]), data)
		total += len(base64.StdEncoding.EncodeToString(data))
		raw, err := os.ReadFile(req.Attachments[i].FilePath)
		if err != nil || sha256.Sum256(raw) != original {
			t.Fatalf("original %d changed: %v", i, err)
		}
	}
	t.Logf("6 JPEGs: %d bytes each, %d bytes total before encoding, %d Base64 bytes after", buf.Len(), 6*buf.Len(), total)
	if total > 25<<20 {
		t.Fatalf("encoded payload too large: %d", total)
	}
}

func TestInlineMediaFairShares(t *testing.T) {
	img := testAttachment(t, "noise.png", "image/png", testPNG(t, 192, 192))
	req := model.TurnRequest{Prompt: "Compare."}
	for range 12 {
		req.Attachments = append(req.Attachments, img)
	}
	const budget = 12 * 27000
	text, images := inlineMedia(req, budget)
	if text != req.Prompt || len(images) != 12 {
		t.Fatalf("only %d images: %s", len(images), text)
	}
	left := budget
	for i, img := range images {
		checkPreview(t, img.mime, img.data)
		size := base64.StdEncoding.EncodedLen(len(img.data))
		if size > left/(12-i) {
			t.Fatalf("unfair share at %d: %d of %d", i, size, left)
		}
		left -= size
	}
}

func TestInlineMediaTransparencyAndPassthrough(t *testing.T) {
	for _, mime := range []string{"image/png", "image/gif"} {
		for _, width := range []int{64, 2304} {
			src := image.NewPaletted(image.Rect(0, 0, width, 64), color.Palette{color.Transparent, color.Black})
			for y := range 64 {
				for x := width / 2; x < width; x++ {
					src.SetColorIndex(x, y, 1)
				}
			}
			var buf bytes.Buffer
			var err error
			if mime == "image/png" {
				err = png.Encode(&buf, src)
			} else {
				err = gif.Encode(&buf, src, nil)
			}
			if err != nil {
				t.Fatal(err)
			}
			att := testAttachment(t, "sample", mime, buf.Bytes())
			img, reason := prepareInlineImage(att, inlineImageBudget)
			if reason != "" {
				t.Fatal(reason)
			}
			if width == 64 {
				if img.mime != mime || !bytes.Equal(img.data, buf.Bytes()) {
					t.Fatalf("%s was re-encoded", mime)
				}
				continue
			}
			dst := checkPreview(t, img.mime, img.data)
			if dst.Bounds().Dx() != 2048 || grayAt(dst, 10, 10) < 245 || grayAt(dst, 2000, 10) > 10 {
				t.Fatalf("%s transparent image did not composite correctly", mime)
			}
		}
	}
}

func grayAt(img image.Image, x, y int) uint8 {
	return color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y
}

func orientedJPEG(t *testing.T, order binary.ByteOrder, orientation int) []byte {
	t.Helper()
	src := image.NewGray(image.Rect(0, 0, 96, 64))
	for y := range 64 {
		for x := range 96 {
			src.SetGray(x, y, color.Gray{Y: uint8(32 + 64*(x/48+2*(y/32)))})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, src, nil); err != nil {
		t.Fatal(err)
	}
	header := []byte{0xff, 0xd8, 0xff, 0xe1, 0, 34, 'E', 'x', 'i', 'f', 0, 0}
	tiff := make([]byte, 26)
	copy(tiff, "MM")
	if order == binary.LittleEndian {
		copy(tiff, "II")
	}
	order.PutUint16(tiff[2:], 42)
	order.PutUint32(tiff[4:], 8)
	order.PutUint16(tiff[8:], 1)
	order.PutUint16(tiff[10:], 0x0112)
	order.PutUint16(tiff[12:], 3)
	order.PutUint32(tiff[14:], 1)
	order.PutUint16(tiff[18:], uint16(orientation))
	return append(append(header, tiff...), buf.Bytes()[2:]...)
}

func TestInlineMediaEXIF(t *testing.T) {
	// Corners in row-major order, with 0 marking the original top left.
	corners := []string{"0123", "1032", "3210", "2301", "0213", "2031", "3120", "1302"}
	for _, order := range []binary.ByteOrder{binary.BigEndian, binary.LittleEndian} {
		for i, want := range corners {
			raw := orientedJPEG(t, order, i+1)
			img, reason := prepareInlineImage(testAttachment(t, "photo.jpg", "image/jpeg", raw), inlineImageBudget)
			if reason != "" {
				t.Fatal(reason)
			}
			if (i == 0) != bytes.Equal(raw, img.data) || jpegOrientation(img.data) != 1 {
				t.Fatalf("unexpected EXIF for orientation %d", i+1)
			}
			dst := checkPreview(t, img.mime, img.data)
			w, h := 96, 64
			if i >= 4 {
				w, h = h, w
			}
			if dst.Bounds().Size() != image.Pt(w, h) {
				t.Fatal(dst.Bounds())
			}
			for j, mark := range want {
				got := int(grayAt(dst, 8+j%2*(w-16), 8+j/2*(h-16)))
				expected := 32 + 64*int(mark-'0')
				if got < expected-4 || got > expected+4 {
					t.Fatalf("%v orientation %d corner %d: got %d, want %d", order, i+1, j, got, expected)
				}
			}
		}
	}
}

func TestInlineMediaDegradation(t *testing.T) {
	oversized := func(w, h uint32) []byte {
		header := testPNG(t, 1, 1)[:33]
		binary.BigEndian.PutUint32(header[16:], w)
		binary.BigEndian.PutUint32(header[20:], h)
		binary.BigEndian.PutUint32(header[29:], crc32.ChecksumIEEE(header[12:29]))
		return header
	}
	large := testAttachment(t, "large.jpg", "image/jpeg", nil)
	if err := os.Truncate(large.FilePath, inlineFileLimit+1); err != nil {
		t.Fatal(err)
	}
	missing := model.Attachment{IsImage: true, MimeType: "image/jpeg", FilePath: filepath.Join(t.TempDir(), "missing.jpg")}
	broken := orientedJPEG(t, binary.BigEndian, 1)
	broken = broken[:len(broken)-30]
	if _, err := jpeg.DecodeConfig(bytes.NewReader(broken)); err != nil {
		t.Fatal(err)
	}
	valid := testAttachment(t, "valid.png", "image/png", testPNG(t, 8, 8))
	req := model.TurnRequest{Role: "chat", Prompt: "Inspect.", Attachments: []model.Attachment{
		testAttachment(t, "broken.jpg", "image/jpeg", broken),
		testAttachment(t, "wide.png", "image/png", oversized(16385, 1)),
		testAttachment(t, "pixels.png", "image/png", oversized(10000, 5001)),
		testAttachment(t, "unknown.bmp", "image/bmp", nil),
		large, missing, valid,
	}}
	req.Attachments[0].Filename = req.Attachments[0].FilePath
	text, images := inlineMedia(req, inlineEncodedBudget)
	if len(images) != 1 || images[0].mime != "image/png" || !strings.HasPrefix(text, req.Prompt) ||
		strings.ContainsAny(text, `/\`) || strings.Count(text, "Skipped inline image") != 6 {
		t.Fatalf("unexpected fallback: %s (%d images)", text, len(images))
	}
	for _, msg := range []string{
		`"broken.jpg": cannot decode`, `"wide.png": unsafe image dimensions`, `"pixels.png": unsafe image dimensions`,
		`"unknown.bmp": unsupported`, `"large.jpg": image file too large`, `"missing.jpg": cannot read`,
	} {
		if !strings.Contains(text, msg) {
			t.Fatalf("missing %q in %s", msg, text)
		}
	}
}

func TestInlineMediaBudgetBoundary(t *testing.T) {
	raw := testPNG(t, 5, 5)
	att := testAttachment(t, "tiny.png", "image/png", raw)
	req := model.TurnRequest{Role: "chat", Attachments: []model.Attachment{att, att}}
	exact := 2 * ((len(raw) + 2) / 3 * 4)
	for _, budget := range []int{0, 4, exact - 1, exact} {
		text, images := inlineMedia(req, budget)
		want := 0
		if budget == exact {
			want = 2
		} else if budget == exact-1 {
			want = 1
		}
		if len(images) != want || strings.Count(text, "inline size budget") != 2-want || strings.Contains(text, att.FilePath) {
			t.Fatalf("budget %d: got %d images and %q", budget, len(images), text)
		}
	}
}

func TestInlineMediaWebP(t *testing.T) {
	// A single-row lossless WebP with one zero symbol in each Huffman tree.
	for _, width := range []int{1, 2304} {
		raw := []byte("RIFF\x14\x00\x00\x00WEBPVP8L\x08\x00\x00\x00\x2f\x00\x00\x00\x10\x88\x88\x08")
		binary.LittleEndian.PutUint16(raw[21:], uint16(width-1))
		img, reason := prepareInlineImage(testAttachment(t, "test.webp", "image/webp", raw), inlineImageBudget)
		if reason != "" {
			t.Fatal(reason)
		}
		if width == 1 {
			if img.mime != "image/webp" || !bytes.Equal(img.data, raw) {
				t.Fatal("small WebP changed")
			}
		} else {
			dst := checkPreview(t, img.mime, img.data)
			if dst.Bounds().Size() != image.Pt(2048, 1) || grayAt(dst, 0, 0) < 245 {
				t.Fatal("incorrect WebP preview")
			}
			// A 1x1 extended canvas must not conceal a larger frame.
			mismatch := append([]byte("RIFF\x26\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00"), make([]byte, 10)...)
			mismatch = append(mismatch, raw[12:]...)
			_, reason = prepareInlineImage(testAttachment(t, "invalid.webp", "image/webp", mismatch), inlineImageBudget)
			if !strings.Contains(reason, "WebP frame") {
				t.Fatalf("unexpected rejection: %q", reason)
			}
		}
	}
}

func TestInlineMediaLastRung(t *testing.T) {
	att := testAttachment(t, "noise.png", "image/png", testPNG(t, 2100, 128))
	src := noiseImage(2100, 128)
	var minimum bytes.Buffer
	if err := jpeg.Encode(&minimum, inlinePreview(src, 1024, 1), &jpeg.Options{Quality: 60}); err != nil {
		t.Fatal(err)
	}
	img, reason := prepareInlineImage(att, minimum.Len())
	if reason != "" || !bytes.Equal(img.data, minimum.Bytes()) {
		t.Fatalf("expected 1024px at q60: %s", reason)
	}
	if img, reason := prepareInlineImage(att, minimum.Len()-1); img.data != nil || !strings.Contains(reason, "budget") {
		t.Fatalf("budget not enforced: %s", reason)
	}
}

func TestSandboxInlineMedia(t *testing.T) {
	data := testPNG(t, 16, 16)
	att := testAttachment(t, "picture", "image/png", data)
	sandbox := &model.CommandSandbox{AttachmentDir: filepath.Dir(att.FilePath)}
	att.ID, att.FilePath = "picture", "/run/terrace-turn/attachments/picture"
	req := model.TurnRequest{Sandbox: sandbox, Attachments: []model.Attachment{att}}
	_, images := inlineMedia(req, 1<<20)
	if len(images) != 1 || !bytes.Equal(images[0].data, data) || req.Attachments[0].FilePath != att.FilePath {
		t.Fatal("sandbox inline image unavailable or guest path changed")
	}
}
