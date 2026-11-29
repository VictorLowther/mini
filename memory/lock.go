package memory

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// withRootLock holds one lock per memory root across a whole read-modify-rename. A
// process-local mutex would not do: /remember reaches the same learned.md from separate
// mini processes, and the lost update this fixes happens between them. O_EXCL is used
// instead of flock so the same code works on every platform mini runs on.
//
// A lock left behind by a crashed process is recovered by age rather than waited out;
// the writer's own release checks it still owns the file before removing it.
//
// shortcut: a live writer stalled longer than lockStale can lose its lock to a waiter;
// move to an advisory lock if a write ever takes that long.
const (
	memoryLockName = ".mini-memory.lock"
	lockStale      = 30 * time.Second
	lockWait       = 5 * time.Second
	lockRetry      = 5 * time.Millisecond
)

func withRootLock(root string, fn func() error) error {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	path := filepath.Join(root, memoryLockName)
	deadline := time.Now().Add(lockWait)
	for {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			defer releaseRootLock(f, path)
			return fn()
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if fi, statErr := os.Stat(path); statErr == nil && time.Since(fi.ModTime()) > lockStale {
			// Several waiters may see the same stale file; only the one that removes
			// it proceeds to recreate it.
			if remErr := os.Remove(path); remErr == nil {
				continue
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("memory: timed out waiting for %s", path)
		}
		time.Sleep(lockRetry)
	}
}

func releaseRootLock(f *os.File, path string) {
	if fi, err := f.Stat(); err == nil {
		if cur, err := os.Stat(path); err == nil && os.SameFile(fi, cur) {
			_ = os.Remove(path)
		}
	}
	_ = f.Close()
}
