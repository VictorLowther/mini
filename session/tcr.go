package session

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/VictorLowther/mini/model"
)

// tcrDir and tcrPath derive result-file locations from the session id and the
// store's base; the path is never stored in a row, so every reader computes it
// with this same expression (Transcript does the same for the model-facing
// extra["tcr_path"]).
func (s *Session) tcrDir() string { return filepath.Join(s.store.tcrBase, s.ID.String()) }

// tcrPathFor is the one spelling of a result-file path, shared by a session's
// own calls and by history hits that name another session's call.
func (s *Store) tcrPathFor(sessionID string, tcno int64) string {
	return filepath.Join(s.tcrBase, sessionID, fmt.Sprintf("%d.log", tcno))
}

func (s *Session) tcrPath(tcno int) string { return s.store.tcrPathFor(s.ID.String(), int64(tcno)) }

// StoreMedia records an image that is already on disk and returns the reference
// the message's extra map carries. It symlinks rather than copies: the file a
// read or a drop pointed at is already stored somewhere, and duplicating every
// screenshot into tcr would double the bytes for the life of the session. The
// link target is absolute because a relative one would resolve against this
// media directory, not the cwd the model named.
//
// Naming is keyed by source path and size, not by content: hashing the bytes
// would read the whole file on every attach, which is the cost this avoids.
// Two paths holding identical pixels get two tiny links, which is fine. A
// filesystem that refuses symlinks falls back to a copy, so the reference
// always names bytes that outlive a source file being moved.
//
// Keeping the payload out of the turns row is why a media message still has a
// string content and cannot be silently stored as an empty turn.
func (s *Session) StoreMedia(source, mime string, size int64) (model.Media, error) {
	abs, err := filepath.Abs(source)
	if err != nil {
		return model.Media{}, fmt.Errorf("session store: resolve media source %s: %w", source, err)
	}
	dir := filepath.Join(s.tcrDir(), "media")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return model.Media{}, fmt.Errorf("session store: create %s: %w", dir, err)
	}
	key := sha256.Sum256([]byte(abs + "\x00" + strconv.FormatInt(size, 10)))
	ref := model.Media{
		Path:  filepath.Join(dir, hex.EncodeToString(key[:])+model.Media{Mime: mime}.Ext()),
		Mime:  mime,
		Bytes: size,
	}
	if _, err := os.Lstat(ref.Path); err == nil {
		return ref, nil
	}
	if err := os.Symlink(abs, ref.Path); err == nil {
		return ref, nil
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		return model.Media{}, fmt.Errorf("session store: read media %s: %w", abs, err)
	}
	if err := os.WriteFile(ref.Path, data, 0o600); err != nil {
		return model.Media{}, fmt.Errorf("session store: write media %s: %w", ref.Path, err)
	}
	return ref, nil
}
