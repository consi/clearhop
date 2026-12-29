// Package remote reads parts of a file on a web server, without a download of the complete file.
package remote

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// ErrNoRanges tells that the server can send only complete files.
var ErrNoRanges = errors.New("the server does not support range requests")

// ErrChanged tells that the file on the server is not the same as at the start.
var ErrChanged = errors.New("the file on the server changed during the download")

// File is a file on a web server. All goroutines can use it.
type File struct {
	ctx       context.Context
	client    *http.Client
	url       string
	size      int64
	validator string // ETag or date, to find out if the file changes
	received  atomic.Int64
	requests  atomic.Int64
}

const attempts = 5

var (
	delay = time.Second // before the second attempt
	quiet = time.Minute // the longest time without data from the server
)

// Open asks the server for the size of a file. The context applies to all later reads too.
func Open(ctx context.Context, c *http.Client, url string) (*File, error) {
	f := &File{ctx: ctx, client: c, url: url}
	return f, f.retry(func() error {
		r, err := f.get(0, 1)
		if err != nil {
			return err
		}
		defer r.Body.Close()
		if r.StatusCode == http.StatusOK {
			return ErrNoRanges
		}
		_, total, ok := strings.Cut(r.Header.Get("Content-Range"), "/")
		if f.size, err = strconv.ParseInt(total, 10, 64); !ok || err != nil {
			return ErrNoRanges
		}
		f.validator = validator(r)
		return nil
	})
}

func validator(r *http.Response) string {
	if t := r.Header.Get("ETag"); t != "" && !strings.HasPrefix(t, "W/") {
		return t
	}
	return r.Header.Get("Last-Modified")
}

// Size returns the size of the file in bytes.
func (f *File) Size() int64 { return f.size }

// Received returns the bytes that came from the server.
func (f *File) Received() int64 { return f.received.Load() }

// Requests returns the number of requests.
func (f *File) Requests() int64 { return f.requests.Load() }

type statusError int

func (e statusError) Error() string { return "HTTP status " + strconv.Itoa(int(e)) }

// get asks for n bytes, or for the complete file if n is 0.
func (f *File) get(at, n int64) (*http.Response, error) {
	q, err := http.NewRequestWithContext(f.ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return nil, err
	}
	q.Header.Set("User-Agent", "clearhop/0.1")
	q.Header.Set("Accept-Encoding", "identity") // the ranges are for the stored bytes
	if n > 0 {
		q.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", at, at+n-1))
	}
	if f.validator != "" {
		q.Header.Set("If-Range", f.validator)
	}
	f.requests.Add(1)
	r, err := Do(f.client, q, quiet)
	if err != nil {
		return nil, err
	}
	if r.StatusCode != http.StatusOK && r.StatusCode != http.StatusPartialContent {
		r.Body.Close()
		return nil, statusError(r.StatusCode)
	}
	return r, nil
}

// retry repeats g after errors that can go away. An error of the local disk does not go away.
func (f *File) retry(g func() error) (err error) {
	for i := range attempts {
		if err = g(); err == nil || f.ctx.Err() != nil || errors.Is(err, ErrNoRanges) || errors.Is(err, ErrChanged) {
			return err
		}
		if LocalError(err) {
			return err
		}
		var s statusError
		if errors.As(err, &s) && s >= 400 && s < 500 && s != http.StatusTooManyRequests && s != http.StatusRequestTimeout {
			return fmt.Errorf("%s: %w", f.url, err)
		}
		if i == attempts-1 {
			break
		}
		select {
		case <-time.After(delay << i):
		case <-f.ctx.Done():
			return f.ctx.Err()
		}
	}
	return fmt.Errorf("%s: %w", f.url, err)
}

// ReadAt implements io.ReaderAt. After an interruption, it asks only for the bytes that are missing.
func (f *File) ReadAt(p []byte, at int64) (int, error) {
	want := p[:max(0, min(int64(len(p)), f.size-at))]
	n := 0
	if len(want) > 0 {
		err := f.retry(func() error {
			r, err := f.get(at+int64(n), int64(len(want)-n))
			if err != nil {
				return err
			}
			defer r.Body.Close()
			if r.StatusCode == http.StatusOK || validator(r) != f.validator {
				return ErrChanged
			}
			if !strings.HasPrefix(r.Header.Get("Content-Range"), fmt.Sprintf("bytes %d-", at+int64(n))) {
				return errors.New("the server sent another part of the file")
			}
			k, err := io.ReadFull(r.Body, want[n:])
			f.received.Add(int64(k))
			n += k
			return err
		})
		if err != nil {
			return n, err
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
