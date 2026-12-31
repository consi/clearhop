package gugik

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/consi/clearhop/ridgeline"
)

// Several processes can change a data directory at the same time:
//
//   - Each one shares the lock of the directory. Versions up to 0.0.3 take it alone, so they never work beside another process.
//   - Only one process downloads from GUGiK, see LockFetch.
//   - A tile has a lock while a process reads, changes and writes it, see Catalog.lockTile.
//   - The catalog has a lock while a process writes it. Save keeps the changes of the other processes.
//
// An export only reads, and it reads each tile in one step, so it needs no lock.

// ErrLocked shows that another process has a lock.
var ErrLocked = errors.New("another clearhop process uses this directory")

// Lock reserves a directory for one process.
func Lock(dir string) (unlock func(), err error) { return lockDir(dir, false) }

// Share reserves a data directory for changes together with other processes.
func Share(dir string) (unlock func(), err error) { return lockDir(dir, true) }

func lockDir(dir string, share bool) (unlock func(), err error) {
	if unlock, err = tryLock(filepath.Join(dir, ".lock"), share); err == nil {
		cleanTemp(dir)
	}
	return
}

// LockFetch reserves the downloads for a data directory. Two of them at the same time are not faster, because the server has a
// limit for all connections, and they would download the same files.
func LockFetch(dir string) (unlock func(), err error) {
	unlock, err = tryLock(filepath.Join(dir, locksDir, "fetch"), false)
	if errors.Is(err, ErrLocked) {
		err = fmt.Errorf("another fetch, update or remove is in work for this directory; import and export are possible now: %w", err)
	}
	return
}

const locksDir = ".locks"

// waitLock locks a file, and waits for the other process if necessary.
func waitLock(ctx context.Context, path string) (unlock func(), err error) {
	for {
		if unlock, err = tryLock(path, false); !errors.Is(err, ErrLocked) {
			return
		}
		select {
		case <-time.After(20 * time.Millisecond):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// lockTile reserves a tile for a change. Some tiles have the same lock file, so there are few of them. A goroutine must not hold
// two locks of tiles.
func (c *Catalog) lockTile(ctx context.Context, id ridgeline.TileID) (unlock func(), err error) {
	return waitLock(ctx, filepath.Join(c.dir, locksDir, fmt.Sprintf("tile%02d", (id.E&7)|(id.N&7)<<3)))
}
