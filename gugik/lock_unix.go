//go:build unix

package gugik

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// ErrLocked shows that another process changes the same data directory.
var ErrLocked = errors.New("another clearhop process uses this directory")

// Lock reserves a data directory for changes. The system releases the lock when the process stops, also after a crash.
func Lock(dir string) (unlock func(), err error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, ErrLocked
		}
		return nil, err
	}
	cleanTemp(dir)
	return func() { f.Close() }, nil
}

// FreeBytes returns the free space of the file system that contains dir, or -1 if it is not known.
func FreeBytes(dir string) int64 {
	var s unix.Statfs_t
	for unix.Statfs(dir, &s) != nil {
		up := filepath.Dir(dir)
		if up == dir {
			return -1
		}
		dir = up
	}
	return int64(s.Bavail) * int64(s.Bsize)
}
