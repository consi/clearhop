package web

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"time"

	"github.com/consi/clearhop/ridgeline"
)

// quiet reports the same problem only one time in an hour. A damaged tile, for example, is a problem for each view that has it.
func quiet(report func(string, ...any)) func(string, ...any) {
	if report == nil {
		return func(string, ...any) {}
	}
	var mu sync.Mutex
	seen := map[string]time.Time{}
	return func(f string, a ...any) {
		text := fmt.Sprintf(f, a...)
		mu.Lock()
		defer mu.Unlock()
		if t, ok := seen[text]; ok && time.Since(t) < time.Hour {
			return
		}
		if len(seen) > 1000 {
			clear(seen)
		}
		seen[text] = time.Now()
		report("%s", text)
	}
}

// failed reports an error of a calculation if its cause is in the data or in the server. The user of the browser sees all errors,
// but only the person at the server can repair these.
func (s *Server) failed(what string, err error) {
	var file *fs.PathError
	if errors.Is(err, context.Canceled) {
		return
	}
	if errors.Is(err, ridgeline.ErrCorrupt) || errors.Is(err, ridgeline.ErrVersion) || errors.As(err, &file) {
		s.report("%s: %v", what, err)
	}
}
