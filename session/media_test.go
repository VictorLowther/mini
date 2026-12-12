package session

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/VictorLowther/mini/model"
)

func TestStoreMediaDedupesByIdentityAndLivesUnderTheSession(t *testing.T) {
	dir := t.TempDir()
	store, err := Open(filepath.Join(dir, "sessions.db"), filepath.Join(dir, "tcr"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	sess, err := store.Create(Row{Title: "t", Workdir: dir, Project: "p", ModelName: "m"})
	if err != nil {
		t.Fatal(err)
	}
	data := append([]byte("\x89PNG\r\n\x1a\n"), []byte("pixels")...)
	source := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(source, data, 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := sess.StoreMedia(source, "image/png", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	second, err := sess.StoreMedia(source, "image/png", int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(first.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is a copy, want a symlink to the source", first.Path)
	}
	target, err := os.Readlink(first.Path)
	if err != nil || target != source {
		t.Fatalf("link target = %q, err = %v; want %q", target, err, source)
	}
	if first.Path != second.Path {
		t.Fatalf("identical bytes stored twice: %s and %s", first.Path, second.Path)
	}
	if filepath.Dir(first.Path) != filepath.Join(dir, "tcr", sess.ID.String(), "media") {
		t.Fatalf("media path = %s, want it under the session's tcr directory", first.Path)
	}
	if got, err := os.ReadFile(first.Path); err != nil || string(got) != string(data) {
		t.Fatalf("stored bytes = %q, err = %v", got, err)
	}
	if first.Bytes != int64(len(data)) || (model.Media{Mime: first.Mime}).Ext() != ".png" {
		t.Fatalf("reference = %+v", first)
	}
}
