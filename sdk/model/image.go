package model

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"slices"

	_ "golang.org/x/image/webp"
)

// MaxImageBytes bounds an encoded image before decoding or retaining it.
const MaxImageBytes = 20 << 20

// ImageFormats returns an owned list of every media type NewImage accepts. It is
// the input support assumed for a model that does not implement ImageInput.
func ImageFormats() []string {
	return []string{"image/png", "image/jpeg", "image/webp", "image/gif"}
}

// Image is an immutable encoded static image. Copies share frozen encoded storage.
type Image struct {
	data          string
	mime          string
	width, height int
}

// NewImage validates encoded image bytes and freezes them. Empty mime detects the format.
func NewImage(mime string, data []byte) (Image, error) {
	if len(data) == 0 || len(data) > MaxImageBytes {
		return Image{}, fmt.Errorf("image must contain between 1 and %d encoded bytes", MaxImageBytes)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, fmt.Errorf("invalid image: %w", err)
	}
	actual := map[string]string{"png": "image/png", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp"}[format]
	if actual == "" || mime != "" && mime != actual {
		return Image{}, fmt.Errorf("image MIME type does not match encoded format")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width) > 100_000_000/int64(cfg.Height) {
		return Image{}, fmt.Errorf("image dimensions exceed limit")
	}
	if err = validateStaticImage(format, data); err != nil {
		return Image{}, err
	}
	if _, _, err = image.Decode(bytes.NewReader(data)); err != nil {
		return Image{}, fmt.Errorf("invalid image: %w", err)
	}
	return Image{string(data), actual, cfg.Width, cfg.Height}, nil
}

// Empty reports whether an image is absent.
func (i Image) Empty() bool { return i.data == "" }

// MIMEType returns the validated media type.
func (i Image) MIMEType() string { return i.mime }

// Bytes returns an owned copy of the original encoded bytes.
func (i Image) Bytes() []byte { return []byte(i.data) }

// Width returns the encoded image width.
func (i Image) Width() int { return i.width }

// Height returns the encoded image height.
func (i Image) Height() int { return i.height }

// Len returns the encoded byte count without copying.
func (i Image) Len() int { return len(i.data) }
func (i Image) MarshalJSON() ([]byte, error) {
	if i.Empty() {
		return []byte("null"), nil
	}
	return json.Marshal(struct {
		MIME string `json:"mime_type"`
		Data []byte `json:"data"`
	}{i.mime, []byte(i.data)})
}
func (i *Image) UnmarshalJSON(b []byte) error {
	if bytes.Equal(b, []byte("null")) {
		*i = Image{}
		return nil
	}
	if len(b) > MaxImageBytes*4/3+1024 {
		return fmt.Errorf("image JSON exceeds limit")
	}
	var v struct {
		MIME string `json:"mime_type"`
		Data []byte `json:"data"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	im, err := NewImage(v.MIME, v.Data)
	if err == nil {
		*i = im
	}
	return err
}

func validateStaticImage(format string, data []byte) error {
	switch format {
	case "png":
		for pos := 8; pos+12 <= len(data); {
			n := uint64(binary.BigEndian.Uint32(data[pos : pos+4]))
			if n > uint64(len(data)-pos-12) {
				return fmt.Errorf("invalid PNG chunk")
			}
			if string(data[pos+4:pos+8]) == "acTL" {
				return fmt.Errorf("animated PNG is unsupported")
			}
			pos += int(n) + 12
		}
	case "webp":
		for pos := 12; pos+8 <= len(data); {
			n := uint64(binary.LittleEndian.Uint32(data[pos+4 : pos+8]))
			if n > uint64(len(data)-pos-8) {
				return fmt.Errorf("invalid WebP chunk")
			}
			kind := string(data[pos : pos+4])
			if kind == "ANIM" || kind == "ANMF" || kind == "VP8X" && n > 0 && data[pos+8]&2 != 0 {
				return fmt.Errorf("animated WebP is unsupported")
			}
			pos += 8 + int(n) + (int(n) & 1)
		}
	case "gif":
		return validateStaticGIF(data)
	}
	return nil
}
func validateStaticGIF(data []byte) error {
	if len(data) < 13 {
		return fmt.Errorf("invalid GIF")
	}
	pos := 13
	if data[10]&0x80 != 0 {
		pos += 3 * (1 << ((data[10] & 7) + 1))
	}
	frames := 0
	for pos < len(data) {
		tag := data[pos]
		pos++
		switch tag {
		case 0x3b:
			if frames == 1 {
				return nil
			}
			return fmt.Errorf("GIF has no image")
		case 0x21:
			if pos >= len(data) {
				return fmt.Errorf("invalid GIF extension")
			}
			pos++
		case 0x2c:
			frames++
			if frames > 1 {
				return fmt.Errorf("animated GIF is unsupported")
			}
			if len(data)-pos < 9 {
				return fmt.Errorf("invalid GIF image")
			}
			flags := data[pos+8]
			pos += 9
			if flags&0x80 != 0 {
				pos += 3 * (1 << ((flags & 7) + 1))
			}
			pos++
		default:
			return fmt.Errorf("invalid GIF block")
		}
		for {
			if pos >= len(data) {
				return fmt.Errorf("invalid GIF data")
			}
			n := int(data[pos])
			pos++
			if n == 0 {
				break
			}
			if n > len(data)-pos {
				return fmt.Errorf("invalid GIF data")
			}
			pos += n
		}
	}
	return fmt.Errorf("GIF has no trailer")
}

// PrepareImageInput projects images for one destination without modifying retained history.
func PrepareImageInput(m Model, req Request, enabled bool) (Request, error) {
	formats := ImageFormats()
	if capable, ok := m.(ImageInput); ok {
		formats = capable.ImageInputFormats()
	}
	needs := func(parts []ContentPart) bool {
		for _, p := range parts {
			if !p.Image.Empty() && (!enabled || !slices.Contains(formats, p.Image.MIMEType())) {
				return true
			}
		}
		return false
	}
	changed := false
	for _, msg := range req.Messages().All() {
		if needs(msg.contentParts()) {
			changed = true
			break
		}
		for _, r := range msg.ToolResults().All() {
			if needs(r.contentParts()) {
				changed = true
				break
			}
		}
		if changed {
			break
		}
	}
	if !changed {
		return req, nil
	}
	project := func(parts []ContentPart) []ContentPart {
		if parts == nil {
			return nil
		}
		out := slices.Clone(parts)
		for i, p := range out {
			if !p.Image.Empty() && (!enabled || !slices.Contains(formats, p.Image.MIMEType())) {
				out[i] = ContentPart{Text: ContentText([]ContentPart{p})}
			}
		}
		return out
	}
	in := req.Input()
	visit := func(messages []Message) {
		for i, msg := range messages {
			affected := needs(msg.contentParts())
			for _, r := range msg.ToolResults().All() {
				affected = affected || needs(r.contentParts())
			}
			if !affected {
				continue
			}
			v := msg.Input()
			v.Content = project(v.Content)
			changed := !slices.Equal(v.Content, msg.contentParts())
			for j, r := range v.ToolResults {
				if !needs(r.contentParts()) {
					continue
				}
				ri := r.Input()
				ri.Content = project(ri.Content)
				if !slices.Equal(ri.Content, r.contentParts()) {
					v.ToolResults[j] = NewToolResult(ri)
					changed = true
				}
			}
			if changed {
				messages[i] = NewMessage(v)
			}
		}
	}
	visit(in.Messages)
	visit(in.RequestOnlyMessages)
	return NewRequest(in), nil
}
