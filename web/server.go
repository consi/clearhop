// Package web serves the map and the link calculator to browsers. One WebSocket for each browser carries everything that changes
// with the view: binary messages for the map and JSON for the calculations. PROTOCOL.md describes the messages.
package web

import (
	"bytes"
	"compress/gzip"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/consi/clearhop/area"
	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/view"
)

// The build of the frontend in ui/ writes dist. It is in the repository, so Go can build the program without Node.
//
//go:embed all:dist
var dist embed.FS

// Options are the settings of a server.
type Options struct {
	Version string                        // of the program
	Report  func(format string, a ...any) // gets problems that do not stop the server
}

// Server has the data that all browsers use.
type Server struct {
	st       *ridgeline.Store
	engine   *view.Engine
	m        *area.Map
	files    map[string]asset
	room     chan struct{} // calculations at the same time
	covers   chan struct{} // coverage maps at the same time
	previews chan struct{} // the first, coarse maps
	exports  chan struct{} // new calculations for files at the same time
	losses   lossCache
	offers   sync.Map // address -> file
	report   func(string, ...any)
	version  string // of the program
}

type asset struct {
	kind         string
	plain, zip   []byte
	tag          string
	neverChanges bool
}

// New makes a server for a store.
func New(st *ridgeline.Store, o Options) (*Server, error) {
	o.Report = quiet(o.Report)
	e, err := view.New(st, view.Options{Dir: filepath.Join(st.Dir(), "overview"), Report: o.Report})
	if err != nil {
		return nil, err
	}
	m, err := area.Poland()
	if err != nil {
		return nil, err
	}
	s := &Server{st: st, engine: e, m: m, files: map[string]asset{}, losses: lossCache{most: mostExport}, covers: make(chan struct{}, 2), previews: make(chan struct{}, 4), exports: make(chan struct{}, 1), room: make(chan struct{}, max(1, runtime.GOMAXPROCS(0)/2)), report: o.Report, version: o.Version}
	places, err := json.Marshal(findPlaces(m.Borders))
	if err != nil {
		return nil, err
	}
	s.add("/places.json", places, false)
	return s, fs.WalkDir(dist, "dist", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := dist.ReadFile(p)
		name := strings.TrimPrefix(p, "dist")
		s.add(name, b, strings.HasPrefix(name, "/assets/")) // these names have a hash of the content
		return err
	})
}

func (s *Server) add(name string, b []byte, never bool) {
	a := asset{kind: mime.TypeByExtension(path.Ext(name)), plain: b, neverChanges: never, tag: fmt.Sprintf(`"%x"`, checksum(b))}
	if a.kind == "" {
		a.kind = "application/octet-stream"
	}
	var z bytes.Buffer
	w, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
	w.Write(b)
	if w.Close(); z.Len() < len(b)*9/10 {
		a.zip = z.Bytes()
	}
	s.files[name] = a
}

// Run listens for browsers until the context ends.
func (s *Server) Run(ctx context.Context, l net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := s.engine.Clean(); err != nil {
		s.report("cannot remove old overviews: %v", err)
	}
	// The caller closes the store after Run, so all work must end before.
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	wg.Go(func() {
		if err := s.engine.Run(ctx); err != nil && ctx.Err() == nil {
			s.report("overviews: %v", err)
		}
	})
	wg.Go(func() { s.follow(ctx) })
	h := &http.Server{Handler: s, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, BaseContext: func(net.Listener) context.Context { return ctx }}
	stop := context.AfterFunc(ctx, func() {
		c, done := context.WithTimeout(context.Background(), 2*time.Second)
		defer done()
		if h.Shutdown(c) != nil {
			h.Close()
		}
	})
	defer stop()
	if err := h.Serve(slowListener{l}); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// calm is the shortest time between two changes of the data. Each change makes all browsers load the map again, and an
// installation can change a tile each few seconds.
const calm = 20 * time.Second

// follow finds data that "clearhop doctor" installs while the server runs.
func (s *Server) follow(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	climate := s.climateStamp()
	var changed time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if c := s.climateStamp(); c != climate {
				climate = c
				s.st.Refresh()
				s.losses.drop(nil)
				s.engine.Notify()
			}
			if time.Since(changed) < calm {
				continue
			}
			if now, err := s.engine.Refresh(); err != nil {
				s.report("cannot read the data directory: %v", err)
			} else if now {
				changed = time.Now()
			}
		}
	}
}

// climateStamp identifies the version of the climate file. It is empty without the file.
func (s *Server) climateStamp() string {
	i, err := os.Stat(filepath.Join(s.st.Dir(), ridgeline.ClimateFile))
	if err != nil {
		return ""
	}
	return fmt.Sprint(i.Size(), i.ModTime().UnixNano())
}

// slowListener gives the connections a small send buffer. Tiles thus wait in the queue of the server, where a browser can cancel
// them, and not in the network.
type slowListener struct{ net.Listener }

func (l slowListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if t, ok := c.(*net.TCPConn); ok {
		t.SetWriteBuffer(256 << 10)
	}
	return c, err
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; frame-ancestors 'none'; base-uri 'none'")
	if r.URL.Path == "/ws" {
		s.socket(w, r)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/files/") && r.Method == http.MethodGet {
		s.deliver(w, r)
		return
	}
	name := r.URL.Path
	if name == "/" {
		name = "/index.html"
	}
	a, ok := s.files[name]
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.Set("Content-Type", a.kind)
	h.Set("ETag", a.tag)
	h.Set("Vary", "Accept-Encoding")
	if h.Set("Cache-Control", "no-cache"); a.neverChanges {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	if r.Header.Get("If-None-Match") == a.tag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	b := a.plain
	if a.zip != nil && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
		h.Set("Content-Encoding", "gzip")
		b = a.zip
	}
	h.Set("Content-Length", fmt.Sprint(len(b)))
	if r.Method == http.MethodGet {
		w.Write(b)
	}
}
