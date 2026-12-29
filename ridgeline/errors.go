package ridgeline

import (
	"errors"
	"fmt"

	"github.com/consi/clearhop/ridgeline/internal/rans"
)

var (
	// ErrNoData shows that the store has no data for a place.
	ErrNoData = errors.New("ridgeline: no data for this area")
	// ErrCorrupt shows that a file is damaged.
	ErrCorrupt = errors.New("ridgeline: corrupt data")
	// ErrVersion shows that a file needs a newer version of this package.
	ErrVersion = errors.New("ridgeline: unsupported file version")
	// ErrClosed shows that the store or the cursor is closed.
	ErrClosed = errors.New("ridgeline: closed")
)

func corrupt(f string, a ...any) error { return fmt.Errorf("%w: %s", ErrCorrupt, fmt.Sprintf(f, a...)) }

// guard changes a panic that damaged input causes into ErrCorrupt.
func guard(err *error, what string) {
	if r := recover(); r != nil {
		*err = corrupt("%s: %v", what, r)
	}
}

// complete returns an error if a stream is damaged.
func complete(r *rans.Reader, what string) error {
	if !r.Complete() {
		return corrupt("%s: the data stream is damaged", what)
	}
	return nil
}

// ErrNotExport tells that a file is not an export file, so no part of it was used.
var ErrNotExport = errors.New("ridgeline: this is not an export file (" + ExportExt + ")")
