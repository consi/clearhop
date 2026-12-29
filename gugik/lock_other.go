//go:build !unix

package gugik

import (
	"errors"
	"os"
	"path/filepath"
)

// ErrLocked shows that another process changes the same data directory.
var ErrLocked = errors.New("another clearhop process uses this directory")

// Lock reserves a data directory for changes. An open file cannot be deleted on Windows, so an old lock file is harmless.
func Lock(dir string) (unlock func(), err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	name := filepath.Join(dir, ".lock")
	if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
		return nil, ErrLocked
	}
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o644)
	if err != nil {
		return nil, ErrLocked
	}
	cleanTemp(dir)
	return func() { f.Close(); os.Remove(name) }, nil
}

// FreeBytes returns the free space of the file system that contains dir, or -1 if it is not known.
func FreeBytes(string) int64 { return -1 }
