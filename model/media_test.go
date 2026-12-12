package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var tinyPNG = append([]byte("\x89PNG\r\n\x1a\n"), []byte("not really a full image, but the sniff only reads the header")...)

func TestImageMimeSniffsMagicNotExtension(t *testing.T) {
	cases := []struct{ name, data, want string }{
		{"png", string(tinyPNG), "image/png"},
		{"jpeg", "\xff\xd8\xff\xe0junk", "image/jpeg"},
		{"gif", "GIF89a.....", "image/gif"},
		{"webp", "RIFF????WEBPVP8 ", "image/webp"},
		{"bmp", "BM..........", "image/bmp"},
		{"text", "just a file with no magic", ""},
	}
	for _, tc := range cases {
		if got := ImageMime([]byte(tc.data)); got != tc.want {
			t.Errorf("%s: ImageMime = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestMediaRefsSurviveTheStoreRoundTrip(t *testing.T) {
	refs := []Media{{Path: "/tmp/a.png", Mime: "image/png", Bytes: 12}}
	m := WithMedia(Message{"role": "tool", "content": "(see attached image)"}, refs)
	raw, err := json.Marshal(m["extra"])
	if err != nil {
		t.Fatal(err)
	}
	var extra map[string]any
	if err := json.Unmarshal(raw, &extra); err != nil {
		t.Fatal(err)
	}
	loaded := MediaOf(Message{"extra": extra})
	if len(loaded) != 1 || loaded[0] != refs[0] {
		t.Fatalf("after the store round trip: %+v, want %+v", loaded, refs)
	}
}

func TestProjectMediaHoistsToolBatchToOneUserTurn(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.png")
	if err := os.WriteFile(path, tinyPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	ref := Media{Path: path, Mime: "image/png", Bytes: int64(len(tinyPNG))}
	msgs := []Message{
		{"role": "user", "content": "look at this"},
		WithMedia(Message{"role": "tool", "content": "(see attached image)", "tool_call_id": "c1"}, []Media{ref}),
		WithMedia(Message{"role": "tool", "content": "(see attached image)", "tool_call_id": "c2"}, []Media{ref}),
	}
	got := projectMedia(msgs, true)
	if len(got) != 4 {
		t.Fatalf("projected %d messages, want 4: %+v", len(got), got)
	}
	for _, i := range []int{1, 2} {
		if c, _ := got[i]["content"].(string); c != "(see attached image)" {
			t.Errorf("tool row %d content = %v, want the placeholder", i, got[i]["content"])
		}
		if MediaOf(got[i]) != nil {
			t.Errorf("tool row %d still carries refs; they must not reach the wire", i)
		}
	}
	hoist := got[3]
	if hoist["role"] != "user" {
		t.Fatalf("hoist role = %v, want user", hoist["role"])
	}
	parts, ok := hoist["content"].([]any)
	if !ok || len(parts) != 3 {
		t.Fatalf("hoist parts = %#v, want text plus two images", hoist["content"])
	}
	text, _ := parts[0].(map[string]any)["text"].(string)
	if text != MediaLabel {
		t.Errorf("hoist text = %q, want %q", text, MediaLabel)
	}
	for _, p := range parts[1:] {
		part, ok := p.(map[string]any)
		if !ok || part["type"] != "image_url" {
			t.Fatalf("part = %#v, want an image_url part", p)
		}
		url, _ := part["image_url"].(map[string]any)["url"].(string)
		if !strings.HasPrefix(url, "data:image/png;base64,") {
			t.Errorf("url prefix = %q", url)
		}
	}
	// Projecting the result again must not hoist twice: the refs were stripped
	// from the tool rows and the synthetic row has none of its own.
	if len(projectMedia(got, true)) != 4 {
		t.Fatal("re-projection duplicated the hoist")
	}
}

func TestProjectMediaStripsWhenUnsupported(t *testing.T) {
	msgs := []Message{WithMedia(Message{"role": "tool", "content": "placeholder"}, []Media{{Path: "/tmp/a.png", Mime: "image/png"}})}
	got := projectMedia(msgs, false)
	if len(got) != 1 || MediaOf(got[0]) != nil {
		t.Fatalf("text-only projection = %+v, want the row with refs stripped", got)
	}
	if _, ok := got[0]["content"].([]any); ok {
		t.Fatal("a text-only model received a part array")
	}
}

func TestEstimateMessageTokensPricesMedia(t *testing.T) {
	plain := EstimateMessageTokens(Message{"content": "hi"})
	withImage := EstimateMessageTokens(WithMedia(Message{"content": "hi"}, []Media{{Path: "/tmp/a.png", Mime: "image/png"}}))
	if withImage-plain != MediaTokens {
		t.Fatalf("media cost = %d, want %d", withImage-plain, MediaTokens)
	}
}

func TestProjectMediaDropsADanglingReferenceInsteadOfFailingTheRequest(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "gone.png")
	if err := os.Symlink(filepath.Join(dir, "moved.png"), link); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	msgs := []Message{
		WithMedia(Message{"role": "tool", "content": "(see attached image)"}, []Media{{Path: link, Mime: "image/png"}}),
	}
	got := projectMedia(msgs, true)
	if len(got) != 1 {
		t.Fatalf("projected %d messages, want the tool row alone: %+v", len(got), got)
	}
	if _, ok := got[0]["content"].([]any); ok {
		t.Fatal("a dangling image still produced a part array")
	}
}
