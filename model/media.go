package model

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// MediaRefsKey is the extra key that carries a message's image references.
// The reference names a symlink under the session's tcr directory pointing at
// the file the read opened, so no bytes are duplicated. The message holds only
// paths, so RecordMessage keeps writing a string content and a resumed turn
// still knows what the model saw. Like every other extra key it is stripped
// before the wire (Sushi.requestBody) and becomes an image_url part at the
// boundary.
const MediaRefsKey = "media_refs"

// MaxImageBytes bounds one attached image. 8 MiB is sushi's own view_image
// limit: a larger screenshot is a performance problem, not a correctness one,
// and every local server accepts far bigger request bodies than this.
const MaxImageBytes = 8 << 20

// SniffBytes is the head ImageMime looks at. Bounded so probing a 2 GB file
// costs one small read, the same reason binarySniffBytes exists in read.go.
const SniffBytes = 512

// MediaTokens is what one attached image costs in the tokenizer-free estimate.
// It is deliberately conservative: a part array used to cost the flat
// messageFrameTokens (8), which let a screenshot blow the real window while
// the compaction budget still said there was room.
const MediaTokens = 1000

// Media is one image reference carried in a message's extra map.
type Media struct {
	Path  string `json:"path"`
	Mime  string `json:"mime"`
	Bytes int64  `json:"bytes"`
}

// ImageMime names an image format from its magic bytes, or "" when the head is
// not one of the five formats sushi can decode. Sniffing rather than trusting
// the extension matters: crush reorders its reader for the same reason, because
// Anthropic 400s when a declared media type disagrees with the payload.
func ImageMime(head []byte) string {
	switch {
	case bytes.HasPrefix(head, []byte("\x89PNG\r\n\x1a\n")):
		return "image/png"
	case len(head) >= 3 && head[0] == 0xff && head[1] == 0xd8 && head[2] == 0xff:
		return "image/jpeg"
	case bytes.HasPrefix(head, []byte("GIF87a")), bytes.HasPrefix(head, []byte("GIF89a")):
		return "image/gif"
	case len(head) >= 12 && bytes.Equal(head[:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")):
		return "image/webp"
	case len(head) >= 2 && head[0] == 'B' && head[1] == 'M':
		return "image/bmp"
	}
	return ""
}

// ProbeImage sniffs the head of a regular file and returns its MIME and total
// size. It does not read the whole file: the caller decides whether the size is
// worth loading. A non-image returns an empty MIME without an error, which is
// how the read tool tells "binary but not an image" apart from an I/O failure.
func ProbeImage(path string) (string, int64, error) {
	// Stat before open: a FIFO with no writer would block on Open forever,
	// and this probe runs on the agent goroutine. Non-regular files are not
	// images here; model.ReadFile gives them its own refusal.
	info, err := os.Stat(path)
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return "", info.Size(), nil
	}
	f, err := os.Open(path)
	if err != nil {
		return "", info.Size(), err
	}
	defer f.Close()
	head := make([]byte, min(SniffBytes, int(max(info.Size(), 0))))
	n, err := f.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", info.Size(), err
	}
	return ImageMime(head[:n]), info.Size(), nil
}

// DataURL renders a reference as the OpenAI-compatible chat part value every
// surveyed server accepts. The object form ({"url": data:...}) is the one
// llama.cpp needs; the bare string form is read as an empty object there.
func (m Media) DataURL() (string, error) {
	b, err := os.ReadFile(m.Path)
	if err != nil {
		return "", fmt.Errorf("media %s: %w", m.Path, err)
	}
	return "data:" + m.Mime + ";base64," + base64.StdEncoding.EncodeToString(b), nil
}

// Ext returns the filename suffix for the reference's MIME type.
func (m Media) Ext() string {
	switch m.Mime {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/bmp":
		return ".bmp"
	}
	return ".img"
}

// MediaOf reads a message's image references. A live message carries []Media;
// one loaded from the store carries []any of map[string]any because the extra
// column is JSON. Both decode to the same slice so resume cannot lose media.
func MediaOf(m Message) []Media {
	extra, _ := m["extra"].(map[string]any)
	return mediaOfAny(extra[MediaRefsKey])
}

func mediaOfAny(raw any) []Media {
	switch v := raw.(type) {
	case []Media:
		return append([]Media(nil), v...)
	case []any:
		out := make([]Media, 0, len(v))
		for _, one := range v {
			if m, ok := mediaOne(one); ok {
				out = append(out, m)
			}
		}
		return out
	case []map[string]any:
		out := make([]Media, 0, len(v))
		for _, one := range v {
			out = append(out, Media{
				Path:  stringOf(one["path"]),
				Mime:  stringOf(one["mime"]),
				Bytes: int64Of(one["bytes"]),
			})
		}
		return out
	}
	return nil
}

func mediaOne(raw any) (Media, bool) {
	switch v := raw.(type) {
	case Media:
		return v, true
	case map[string]any:
		return Media{
			Path:  stringOf(v["path"]),
			Mime:  stringOf(v["mime"]),
			Bytes: int64Of(v["bytes"]),
		}, true
	}
	return Media{}, false
}

func stringOf(v any) string {
	s, _ := v.(string)
	return s
}

func int64Of(v any) int64 {
	switch n := v.(type) {
	case float64:
		return int64(n)
	case int:
		return int64(n)
	case int64:
		return n
	case json.Number:
		i, _ := strconv.ParseInt(string(n), 10, 64)
		return i
	case string:
		i, _ := strconv.ParseInt(n, 10, 64)
		return i
	}
	return 0
}

// WithMedia returns a copy of a message with the references attached. Copies
// matter because ProjectContext hands the same Message maps to callers that
// price the context; mutating one in place would leak attachments into the
// transcript held by the loop.
func WithMedia(m Message, refs []Media) Message {
	out := make(Message, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	extra := make(map[string]any, len(out)+1)
	if old, ok := m["extra"].(map[string]any); ok {
		for k, v := range old {
			extra[k] = v
		}
	}
	if len(refs) == 0 {
		delete(extra, MediaRefsKey)
	} else {
		extra[MediaRefsKey] = append([]Media(nil), refs...)
	}
	out["extra"] = extra
	return out
}

// ImagePart is the chat-completions content part mini sends for one image.
func (m Media) ImagePart() (map[string]any, error) {
	url, err := m.DataURL()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"type":      "image_url",
		"image_url": map[string]any{"url": url},
	}, nil
}

// MediaLabel is the one-line text that accompanies a hoisted batch of images.
// It is short, names the producer, and says nothing about what the image shows.
const MediaLabel = "Image output from `read`:"

// MediaOmitted is the placeholder a text-only model sees instead of the image.
const MediaOmitted = "[image omitted: this model does not support image input; switch to a vision-capable model, or use byte_offset/byte_count to read the bytes]"

// MediaObservation is the one-line observation a successful image read reports.
func MediaObservation(path string, m Media) string {
	return fmt.Sprintf("image attached: %s (%s, %s)", path, strings.TrimPrefix(m.Mime, "image/"), humanBytes(int(m.Bytes)))
}

// projectMedia turns stored references into wire parts at the request
// boundary. Tool results keep their text and a placeholder, and one synthetic
// user message carries the batch's images after the tool rows — qwen-code's
// ordering, which keeps parallel tool results contiguous. Media on a user
// message stays on that message, because it was the human's own attachment.
// When the capability is off, references are stripped rather than sent: a
// part array can 400 the whole request on a text-only server.
func projectMedia(msgs []Message, supports bool) []Message {
	out := make([]Message, 0, len(msgs)+1)
	var pending []Media
	flush := func() {
		if len(pending) == 0 {
			return
		}
		parts := []any{map[string]any{"type": "text", "text": MediaLabel}}
		for _, ref := range pending {
			part, err := ref.ImagePart()
			if err != nil {
				continue
			}
			parts = append(parts, part)
		}
		if len(parts) > 1 {
			out = append(out, Message{
				"role":    "user",
				"content": parts,
				"extra":   map[string]any{"synthetic_media": true},
			})
		}
		pending = nil
	}
	for _, m := range msgs {
		refs := MediaOf(m)
		if len(refs) == 0 {
			flush()
			out = append(out, m)
			continue
		}
		if !supports {
			flush()
			out = append(out, WithMedia(m, nil))
			continue
		}
		clean := WithMedia(m, nil)
		if roleOf(m) == "tool" {
			out = append(out, clean)
			pending = append(pending, refs...)
			continue
		}
		flush()
		out = append(out, withParts(clean, refs))
	}
	flush()
	return out
}

// withParts attaches images to a user message's text, preserving the text
// verbatim as the first part. A live Message's content is always a string here,
// which is why the type assertion has a fallback.
func withParts(m Message, refs []Media) Message {
	text, _ := m["content"].(string)
	parts := []any{map[string]any{"type": "text", "text": text}}
	for _, ref := range refs {
		part, err := ref.ImagePart()
		if err != nil {
			continue
		}
		parts = append(parts, part)
	}
	if len(parts) == 1 {
		return m
	}
	out := make(Message, len(m))
	for k, v := range m {
		out[k] = v
	}
	out["content"] = parts
	return out
}
