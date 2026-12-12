package agent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

func writePNG(t *testing.T, dir, name string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	data := append([]byte("\x89PNG\r\n\x1a\n"), []byte(strings.Repeat("x", 32))...)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadImageAttachesRefsWhenModelSeesImages(t *testing.T) {
	dir := t.TempDir()
	path := writePNG(t, dir, "shot.png")
	m := &model.Deterministic{InputImages: true, CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction(path, nil)),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := run(t, l, "read the screenshot"); err != nil {
		t.Fatal(err)
	}
	obs := observations(l)
	if len(obs) != 1 || !strings.Contains(obs[0], "image attached:") {
		t.Fatalf("observation = %v, want an attached-image header", obs)
	}
	var refs []model.Media
	for _, msg := range l.Messages() {
		if got := model.MediaOf(msg); len(got) > 0 {
			refs = append(refs, got...)
		}
	}
	if len(refs) != 1 || refs[0].Mime != "image/png" {
		t.Fatalf("refs = %+v, want one PNG reference in the transcript", refs)
	}
}

func TestReadImageOnTextOnlyModelNamesTheRemedy(t *testing.T) {
	dir := t.TempDir()
	path := writePNG(t, dir, "shot.png")
	m := &model.Deterministic{CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction(path, nil)),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := run(t, l, "read the screenshot"); err != nil {
		t.Fatal(err)
	}
	obs := observations(l)
	if len(obs) != 1 || !strings.Contains(obs[0], "does not support image input") {
		t.Fatalf("observation = %v, want a result naming the remedy", obs)
	}
	for _, msg := range l.Messages() {
		if got := model.MediaOf(msg); len(got) > 0 {
			t.Fatalf("a text-only model was still given media: %+v", got)
		}
	}
}

func TestReadImageBytesStillWorkInByteMode(t *testing.T) {
	dir := t.TempDir()
	path := writePNG(t, dir, "shot.png")
	m := &model.Deterministic{InputImages: true, CostPerCall: 1, Outputs: []model.Message{
		turnActions("reading", readAction(path, map[string]any{"path": path, "byte_offset": 0, "byte_count": 8})),
		done("done"),
	}}
	l, _ := newRecorderLoop(t, m, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := run(t, l, "read the bytes"); err != nil {
		t.Fatal(err)
	}
	obs := observations(l)
	if len(obs) != 1 || !strings.Contains(obs[0], "bytes") || strings.Contains(obs[0], "image attached") {
		t.Fatalf("observation = %v, want a byte range, not an attachment", obs)
	}
	for _, msg := range l.Messages() {
		if got := model.MediaOf(msg); len(got) > 0 {
			t.Fatalf("a byte read attached media: %+v", got)
		}
	}
}

func TestAttachImagesRefusesWhenModelCannotSeeImages(t *testing.T) {
	dir := t.TempDir()
	path := writePNG(t, dir, "shot.png")
	l, _ := newRecorderLoop(t, &model.Deterministic{}, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	if _, err := l.AttachImages([]string{path}); err == nil || !strings.Contains(err.Error(), "cannot see images") {
		t.Fatalf("err = %v, want the capability remedy", err)
	}
}

func TestAttachImagesObeysTheReadPathPolicy(t *testing.T) {
	dir := t.TempDir()
	path := writePNG(t, dir, "secret.png")
	l, _ := newRecorderLoop(t, &model.Deterministic{InputImages: true}, &env.Local{CWD: dir, Timeout: 5 * time.Second})
	l.Paths, _ = model.NewPathPolicy(dir, nil, []string{path}, nil, "deny")
	if _, err := l.AttachImages([]string{path}); err == nil || !strings.Contains(err.Error(), "deny list") {
		t.Fatalf("err = %v, want the read deny list to refuse the attach", err)
	}
}
