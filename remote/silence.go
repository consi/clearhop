package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"time"
)

// ErrSilent tells that the server sent nothing for a long time. It is not a cancelled context, so a caller can try again.
var ErrSilent = errors.New("the server sent nothing for a long time")

// Do sends a request. It gives up with ErrSilent if the server sends no header or no more data for the given time. Close the body
// after use, as with http.Client.
func Do(c *http.Client, q *http.Request, limit time.Duration) (*http.Response, error) {
	ctx, cancel := context.WithCancelCause(q.Context())
	b := &body{ctx: ctx, cancel: cancel, limit: limit, timer: time.AfterFunc(limit, func() { cancel(ErrSilent) })}
	r, err := c.Do(q.WithContext(ctx))
	if err != nil {
		err = b.cause(err)
		b.stop()
		return nil, err
	}
	b.timer.Stop() // Read starts it again
	b.ReadCloser, r.Body = r.Body, b
	return r, nil
}

// body starts the timer again with each part that arrives.
type body struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelCauseFunc
	limit  time.Duration
	timer  *time.Timer
}

func (b *body) Read(p []byte) (int, error) {
	b.timer.Reset(b.limit) // the time that the caller needs for its own work does not count
	n, err := b.ReadCloser.Read(p)
	b.timer.Stop()
	if err != nil && err != io.EOF {
		err = b.cause(err)
	}
	return n, err
}

func (b *body) Close() error {
	defer b.stop()
	return b.ReadCloser.Close()
}

func (b *body) stop() {
	b.timer.Stop()
	b.cancel(nil)
}

// cause replaces the error of the cancelled request.
func (b *body) cause(err error) error {
	if context.Cause(b.ctx) == ErrSilent {
		return ErrSilent
	}
	return err
}

// Download writes a complete file to w. It is for servers without range requests, so it starts again after an interruption.
func Download(ctx context.Context, c *http.Client, url string, w *os.File) (n int64, err error) {
	f := &File{ctx: ctx, client: c, url: url}
	err = f.retry(func() error {
		if err := w.Truncate(0); err != nil {
			return err
		}
		if _, err := w.Seek(0, io.SeekStart); err != nil {
			return err
		}
		r, err := f.get(0, 0)
		if err != nil {
			return err
		}
		defer r.Body.Close()
		if r.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP status %d for a complete file", r.StatusCode)
		}
		n, err = io.Copy(w, r.Body)
		return err
	})
	return n, err
}

// LocalError reports whether an error comes from the disk of this computer, for example because the disk is full. A new attempt
// to download does not help then.
func LocalError(err error) bool {
	var p *fs.PathError
	var l *os.LinkError
	return errors.As(err, &p) || errors.As(err, &l)
}
