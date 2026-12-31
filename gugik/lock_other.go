//go:build !unix

package gugik

import (
	"os"
	"path/filepath"
)

// tryLock locks a file. An open file cannot be deleted on Windows, so an old lock file is harmless. There are no shared locks.
func tryLock(path string, _ bool) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return nil, ErrLocked
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return nil, ErrLocked
	}
	return func() { f.Close(); os.Remove(path) }, nil
}

// FreeBytes returns the free space of the file system that contains dir, or -1 if it is not known.
func FreeBytes(string) int64 { return -1 }
