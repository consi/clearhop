package remote

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestFile(t *testing.T) {
	delay = time.Millisecond
	data := make([]byte, 300000)
	for i := range data {
		data[i] = byte(i * i >> 7)
	}
	var tag atomic.Value
	tag.Store(`"one"`)
	var broken atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/plain":
			w.Write(data)
			return
		case "/none":
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", tag.Load().(string))
		if n := broken.Add(-1); n >= 0 {
			if n%2 == 0 {
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Content-Length", "100000") // the connection breaks in the middle
			w.Header().Set("Content-Range", "bytes 1000-100999/300000")
			w.WriteHeader(http.StatusPartialContent)
			w.Write(data[1000:41000])
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer s.Close()
	f, err := Open(t.Context(), s.Client(), s.URL+"/x")
	if err != nil || f.Size() != int64(len(data)) {
		t.Fatal(f.Size(), err)
	}
	broken.Store(2)
	b := make([]byte, 100000)
	if n, err := f.ReadAt(b, 1000); err != nil || n != len(b) || !bytes.Equal(b, data[1000:101000]) {
		t.Fatal(n, err)
	}
	if f.Received() != 100000 {
		t.Error("received", f.Received(), "bytes")
	}
	if n, err := f.ReadAt(b, 299990); n != 10 || err != io.EOF || !bytes.Equal(b[:10], data[299990:]) {
		t.Error("at the end:", n, err)
	}
	tag.Store(`"two"`)
	if _, err := f.ReadAt(b, 0); !errors.Is(err, ErrChanged) {
		t.Error("a changed file:", err)
	}
	if _, err := Open(t.Context(), s.Client(), s.URL+"/plain"); !errors.Is(err, ErrNoRanges) {
		t.Error("a simple server:", err)
	}
	if _, err := Open(t.Context(), s.Client(), s.URL+"/none"); err == nil {
		t.Error("no error for a missing file")
	}
}

// TestSilent has a server that stops in the middle of an answer and one that does not answer.
func TestSilent(t *testing.T) {
	oldDelay, oldQuiet := delay, quiet
	delay, quiet = time.Millisecond, 50*time.Millisecond
	defer func() { delay, quiet = oldDelay, oldQuiet }()
	data := bytes.Repeat([]byte("clearhop"), 1000)
	var stops atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dead" {
			<-r.Context().Done()
			return
		}
		if r.Header.Get("Range") != "bytes=0-0" && stops.Add(-1) >= 0 {
			w.Header().Set("Content-Length", "8000")
			w.Header().Set("Content-Range", "bytes 0-7999/8000")
			if r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusPartialContent)
			}
			w.Write(data[:3000])
			w.(http.Flusher).Flush()
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/plain" {
			w.Write(data)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
	}))
	defer s.Close()
	f, err := Open(t.Context(), s.Client(), s.URL+"/x")
	if err != nil {
		t.Fatal(err)
	}
	stops.Store(1)
	b := make([]byte, len(data))
	if _, err := f.ReadAt(b, 0); err != nil || !bytes.Equal(b, data) {
		t.Error("the read did not continue:", err)
	}
	if _, err := Open(t.Context(), s.Client(), s.URL+"/dead"); !errors.Is(err, ErrSilent) || errors.Is(err, context.Canceled) {
		t.Error("a dead server:", err)
	}
	w, err := os.CreateTemp(t.TempDir(), "x")
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	stops.Store(1)
	n, err := Download(t.Context(), s.Client(), s.URL+"/plain", w)
	got, _ := os.ReadFile(w.Name())
	if err != nil || n != int64(len(data)) || !bytes.Equal(got, data) {
		t.Error("the complete file:", n, err)
	}
	time.Sleep(2 * quiet) // the timer must not run between two reads
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := Open(ctx, s.Client(), s.URL+"/x"); !errors.Is(err, context.Canceled) {
		t.Error("a stop by the user:", err)
	}
}
