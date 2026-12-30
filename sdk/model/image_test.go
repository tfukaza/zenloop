package model

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/png"
	"strings"
	"testing"
)

func imageFixture(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 2, 3))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}
func TestImageOwnershipAndMessageRoundTrip(t *testing.T) {
	raw := imageFixture(t)
	original := bytes.Clone(raw)
	im, err := NewImage("image/png", raw)
	if err != nil {
		t.Fatal(err)
	}
	raw[0] = 0
	out := im.Bytes()
	out[0] = 0
	if !bytes.Equal(im.Bytes(), original) || im.Width() != 2 || im.Height() != 3 {
		t.Fatal("mutable image")
	}
	parts := []ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}
	m := NewMessage(MessageInput{Role: User, Content: parts})
	parts[0].Text = "changed"
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var restored Message
	if err = json.Unmarshal(b, &restored); err != nil {
		t.Fatal(err)
	}
	if !restored.Equal(m) || restored.Content()[0].Text != "before" {
		t.Fatal("lost content")
	}
	for _, mime := range []string{"image/jpeg", "application/pdf"} {
		if _, err = NewImage(mime, original); err == nil {
			t.Fatal("accepted MIME mismatch")
		}
	}
	if _, err = NewImage("image/png", []byte("bad")); err == nil {
		t.Fatal("accepted corrupt image")
	}
}
func BenchmarkImageSnapshots(b *testing.B) {
	var buf bytes.Buffer
	_ = png.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1024, 1024)))
	im, _ := NewImage("image/png", buf.Bytes())
	m := NewMessage(MessageInput{Role: User, Content: []ContentPart{{Image: im}}})
	b.ReportAllocs()
	for b.Loop() {
		_ = m.Input()
		_ = m.Content()
	}
}

func TestImageRejectsAnimationAndTruncation(t *testing.T) {
	original := imageFixture(t)
	truncated := original[:len(original)/2]
	if _, err := NewImage("image/png", truncated); err == nil {
		t.Fatal("accepted truncated image with valid header")
	}
	var animated bytes.Buffer
	frame := image.NewPaletted(image.Rect(0, 0, 1, 1), color.Palette{color.Black, color.White})
	if err := gif.EncodeAll(&animated, &gif.GIF{Image: []*image.Paletted{frame, frame}, Delay: []int{1, 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := NewImage("image/gif", animated.Bytes()); err == nil {
		t.Fatal("accepted animated GIF")
	}
	var still bytes.Buffer
	if err := gif.Encode(&still, frame, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := NewImage("image/gif", still.Bytes()); err != nil {
		t.Fatal(err)
	}
	// Insert a correctly checksummed APNG animation-control chunk after IHDR.
	chunk := make([]byte, 20)
	binary.BigEndian.PutUint32(chunk, 8)
	copy(chunk[4:], "acTL")
	binary.BigEndian.PutUint32(chunk[8:], 2)
	binary.BigEndian.PutUint32(chunk[16:], crc32.ChecksumIEEE(chunk[4:16]))
	apng := append(bytes.Clone(original[:33]), chunk...)
	apng = append(apng, original[33:]...)
	if _, err := NewImage("image/png", apng); err == nil {
		t.Fatal("accepted animated PNG")
	}
	// The extended WebP animation flag must be rejected before decoding frames.
	webp := append([]byte("RIFF\x16\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00"), []byte{2, 0, 0, 0, 0, 0, 0, 0, 0, 0}...)
	if err := validateStaticImage("webp", webp); err == nil {
		t.Fatal("accepted WebP animation flag")
	}
	if err := validateStaticGIF(animated.Bytes()[:len(animated.Bytes())-1]); err == nil {
		t.Fatal("accepted malformed GIF")
	}
}

type imageProjectionModel struct{ formats []string }

func (imageProjectionModel) ModelID() string { return "projection" }
func (imageProjectionModel) Generate(context.Context, Request) (Response, error) {
	return Response{}, nil
}
func (m imageProjectionModel) ImageInputFormats() []string { return m.formats }
func TestImageProjectionLeavesRetainedContent(t *testing.T) {
	im, err := NewImage("image/png", imageFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	parts := []ContentPart{{Text: "before"}, {Image: im}, {Text: "after"}}
	result := NewToolResult(ToolResultInput{CallID: "call", Data: json.RawMessage(`{"binary":"private"}`), Content: parts, Error: &ToolError{Message: "partial"}})
	req := NewRequest(RequestInput{Messages: []Message{NewMessage(MessageInput{Role: User, Content: parts}), NewMessage(MessageInput{Role: Tool, ToolResults: []ToolResult{result}})}, RequestOnlyMessages: []Message{NewMessage(MessageInput{Role: User, Content: parts})}})
	m := imageProjectionModel{[]string{"image/png"}}
	for _, enabled := range []bool{false, true, false, true} {
		out, err := PrepareImageInput(m, req, enabled)
		if err != nil {
			t.Fatal(err)
		}
		if out.RequestOnlyMessages().Len() != 1 {
			t.Fatal("lost suffix")
		}
		if out.Messages().At(0).Content()[1].Image.Empty() == enabled {
			t.Fatal("wrong user projection")
		}
		r := out.Messages().At(1).ToolResults().At(0)
		if r.Content()[1].Image.Empty() == enabled || !strings.Contains(r.Envelope(), "partial") || strings.Contains(r.Envelope(), "private") {
			t.Fatal("wrong tool projection")
		}
		if req.Messages().At(0).Content()[1].Image.Empty() {
			t.Fatal("mutated history")
		}
	}
	out, _ := PrepareImageInput(imageProjectionModel{}, req, true)
	if !out.Messages().At(0).Content()[1].Image.Empty() {
		t.Fatal("unsupported adapter exposed image")
	}
}
