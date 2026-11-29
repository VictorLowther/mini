package skills

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// withRootLock serialises builtin installs against one another. Two processes can start
// with the same markerless root and race through prune, write and marker; a process-local
// mutex cannot see the other one. O_EXCL keeps this portable, and an old lock is recovered
// after a crash instead of waited out.
//
// shortcut: a live installer stalled longer than installLockStale can lose its lock;
// move to an advisory lock if an install can ever take that long.
const (
	installLockName  = ".mini-builtin.lock"
	installLockStale = 30 * time.Second
	installLockWait  = 5 * time.Second
	installLockRetry = 5 * time.Millisecond
)

func withRootLock(root string, fn func() error) error {
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	path := filepath.Join(root, installLockName)
	deadline := time.Now().Add(installLockWait)
	for {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			defer releaseRootLock(f, path)
			return fn()
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		if fi, statErr := os.Stat(path); statErr == nil && time.Since(fi.ModTime()) > installLockStale {
			if remErr := os.Remove(path); remErr == nil {
				continue
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("skills: timed out waiting for %s", path)
		}
		time.Sleep(installLockRetry)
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
