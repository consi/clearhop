package gugik

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/consi/clearhop/remote"
	"github.com/consi/clearhop/ridgeline"
)

// TestImportNewerFile stops the import of a newer file at the start. The tiles of the old file must stay.
func TestImportNewerFile(t *testing.T) {
	dir := t.TempDir()
	cat, _ := OpenCatalog(dir)
	id := ridgeline.TileID{E: 32, N: 30}
	const key = "county:1404"
	cat.AddImport(key, "County", ImportEntry{File: "old.rlef", ID: "old", Code: "1404", Tiles: []string{id.String()}, Total: 1})
	if err := ridgeline.WriteFileAtomic(id.Path(dir), []byte("tile")); err != nil {
		t.Fatal(err)
	}
	if err := cat.Save(); err != nil {
		t.Fatal(err)
	}
	cat, err := OpenCatalog(dir)
	if err != nil {
		t.Fatal(err)
	}
	if j := cat.Jobs(nil); len(j) != 0 {
		t.Fatalf("before the second import: %+v", j[0].ID)
	}
	cat.AddImport(key, "County", ImportEntry{File: "new.rlef", ID: "new", Code: "1404", Total: 1})
	if j := cat.Jobs(nil); len(j) != 0 {
		t.Fatalf("an interrupted import gives work for tile %v, delete = %v", j[0].ID, j[0].Delete)
	}
	if !cat.TilesOf(key)[id] {
		t.Error("the area does not know its old tile")
	}
	cat.Drop(key)
	if j := cat.Jobs(nil); len(j) != 1 || !j[0].Delete {
		t.Error("the tile stays after the removal of its area")
	}
}

func damage(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	b[len(b)/2] ^= 0xff
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRepair(t *testing.T) {
	srv := newServer(t)
	dir := t.TempDir()
	c := &Client{HTTP: srv.Client(), Base: srv.URL + "/", Cover: srv.URL + "/cover/"}
	sheets, err := c.Sheets(t.Context(), ridgeline.Bounds{MinE: cornerE - 300, MinN: cornerN - 300, MaxE: cornerE + 300, MaxN: cornerN + 300})
	if err != nil {
		t.Fatal(err)
	}
	cat, _ := OpenCatalog(dir)
	cat.Want("east", "East", map[string][]Sheet{"D": sheets["D"]}, nil, false)
	in := &Installer{Client: c, Catalog: cat, Cache: filepath.Join(dir, "cache")}
	if err := in.Run(t.Context(), cat.Jobs(nil)); err != nil {
		t.Fatal(err)
	}
	id := ridgeline.TileID{E: 30, N: 32}
	tiles := cat.TilesOf("east")
	if l, err := cat.DropDamaged(t.Context(), tiles); err != nil || len(l) != 0 {
		t.Fatal("a correct tile:", l, err)
	}
	good, err := os.ReadFile(id.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	damage(t, id.Path(dir))
	if l, err := cat.DropDamaged(t.Context(), tiles); err != nil || !slices.Equal(l, []ridgeline.TileID{id}) {
		t.Fatal("a damaged tile:", l, err)
	}
	j := cat.Jobs(func(*Sheet) bool { return true })
	if len(j) != 1 || !j[0].Fresh {
		t.Fatalf("%+v", j)
	}
	if err := in.Run(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	if p, err := cat.CheckFiles(true, nil); err != nil || len(p) != 0 {
		t.Error(p, err)
	}

	// an import replaces a damaged tile, and other imports in the tile are not complete any more
	cat, _ = OpenCatalog(t.TempDir())
	for _, k := range []string{"a", "b"} {
		cat.AddImport(k, k, ImportEntry{Code: "14", Total: 1})
	}
	merge := func(segment, area string) {
		t.Helper()
		if _, err := cat.MergeTile(t.Context(), id, good, []string{segment}, []string{area}, new(sync.Mutex)); err != nil {
			t.Fatal(err)
		}
	}
	merge("s1", "a")
	damage(t, id.Path(cat.dir))
	if _, err := cat.DropDamaged(t.Context(), cat.TilesOf("a")); err != nil || cat.Installed(id, "s1") || len(cat.Area("a").Import.Tiles) != 0 {
		t.Error("the damaged tile is still installed:", err)
	}
	merge("s1", "a")
	damage(t, id.Path(cat.dir)) // this time nobody examined the tile before
	merge("s2", "b")
	if cat.Installed(id, "s1") || !cat.Installed(id, "s2") || len(cat.Area("a").Import.Tiles) != 0 || len(cat.Area("b").Import.Tiles) != 1 {
		t.Errorf("after the repair: %+v", cat.Areas)
	}
	if p, err := cat.CheckFiles(true, nil); err != nil || len(p) != 0 {
		t.Error(p, err)
	}
	// a correct tile that is not the tile in the catalog keeps its data
	e := cat.Tiles[id.String()]
	e.CRC++
	cat.Tiles[id.String()] = e
	if l, err := cat.DropDamaged(t.Context(), cat.TilesOf("b")); err != nil || len(l) != 0 || cat.Installed(id, "s2") || len(cat.Tiles) != 1 {
		t.Error("a tile with another checksum:", l, err)
	}
	if _, err := os.Stat(id.Path(cat.dir)); err != nil {
		t.Error("the tile is gone")
	}
}

// tileSheets gives one small sheet in each of n tiles.
func tileSheets(url string, n int) (map[string][]Sheet, []testSheet) {
	m, l := map[string][]Sheet{}, []testSheet{}
	for i := range n {
		e, k := float64((30+i)*16384+640), fmt.Sprint(i)
		b := ridgeline.Bounds{MinE: e, MinN: cornerN, MaxE: e + 128, MaxN: cornerN + 128}
		l = append(l, testSheet{k, "KRON86", "r", 2020, b, 0, true})
		m[k] = []Sheet{{ID: k, Year: 2020, Report: "r", Full: true, Bounds: b, Terrain: Raster{fmt.Sprintf("%s/%d_0.zip", url, i), 100, 10}, Surface: Raster{fmt.Sprintf("%s/%d_1.zip", url, i), 100, 10}}}
	}
	return m, l
}

// TestBadFiles has one sheet that is not on the server and one that is a web page at first. The other tile must be built.
func TestBadFiles(t *testing.T) {
	var list []testSheet
	var asked atomic.Int32 // for the damaged file
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var i, surface int
		fmt.Sscanf(filepath.Base(r.URL.Path), "%d_%d", &i, &surface)
		switch {
		case i == 0:
			http.NotFound(w, r)
		case i == 1 && surface == 0 && asked.Add(1) == 1:
			fmt.Fprint(w, "<html>Przerwa techniczna</html>")
		default:
			w.Write(list[i].file(surface == 1, true))
		}
	}))
	defer srv.Close()
	m, l := tileSheets(srv.URL, 3)
	list = l
	dir := t.TempDir()
	cat, _ := OpenCatalog(dir)
	cat.Want("k", "K", m, nil, false)
	var failed atomic.Int32
	in := &Installer{Client: &Client{HTTP: srv.Client()}, Catalog: cat, Cache: filepath.Join(dir, "cache"), Observe: func(e Event) {
		if e.Kind == TileFailed {
			failed.Add(1)
		}
	}}
	err := in.Run(t.Context(), cat.Jobs(nil))
	if !errors.Is(err, ErrMissing) || !strings.Contains(err.Error(), "deleted") || len(cat.Tiles) != 1 || failed.Load() != 2 {
		t.Fatal(len(cat.Tiles), failed.Load(), err)
	}
	if j := cat.Jobs(nil); len(j) != 2 {
		t.Fatal(len(j), "tiles are left, not 2")
	}
	if err = in.Run(t.Context(), cat.Jobs(nil)); !errors.Is(err, ErrMissing) || strings.Contains(err.Error(), "deleted") || len(cat.Tiles) != 2 {
		t.Error("the next run did not get the damaged file again:", len(cat.Tiles), err)
	}
}

// TestServerDown makes sure that the installer does not try all tiles if the server does not work.
func TestServerDown(t *testing.T) {
	old := retryDelay
	retryDelay = 0
	defer func() { retryDelay = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "busy", http.StatusServiceUnavailable) }))
	defer srv.Close()
	m, _ := tileSheets(srv.URL, 8)
	dir := t.TempDir()
	cat, _ := OpenCatalog(dir)
	cat.Want("k", "K", m, nil, false)
	failed := 0
	in := &Installer{Client: &Client{HTTP: srv.Client()}, Catalog: cat, Cache: filepath.Join(dir, "cache"), Observe: func(e Event) {
		if e.Kind == TileFailed {
			failed++
		}
	}}
	if err := in.Run(t.Context(), cat.Jobs(nil)); err == nil || failed != maxFailures {
		t.Error(failed, err)
	}
}

// TestStall makes sure that a silent server does not look like a stop by the user.
func TestStall(t *testing.T) {
	oldDelay, oldLimit := retryDelay, stallLimit
	retryDelay, stallLimit = 0, 30*time.Millisecond
	defer func() { retryDelay, stallLimit = oldDelay, oldLimit }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.Write([]byte("x"))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()
	in := &Installer{Client: &Client{HTTP: srv.Client()}, Cache: t.TempDir()}
	err := in.download(t.Context(), download{url: srv.URL + "/a.zip", file: filepath.Join(in.Cache, "a.zip")})
	if !errors.Is(err, remote.ErrSilent) || errors.Is(err, context.Canceled) {
		t.Error(err)
	}
}

func TestMaintenancePage(t *testing.T) {
	old := retryDelay
	retryDelay = 0
	defer func() { retryDelay = old }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "<html><body><p>Przerwa techniczna</p></body></html>")
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), Base: srv.URL + "/"}
	if l, err := c.Sheets(t.Context(), at(ridgeline.Point{E: cornerE, N: cornerN})); err == nil || !strings.Contains(err.Error(), "<html>") {
		t.Error(len(l), err)
	}
}

func TestRetryLocalError(t *testing.T) {
	n := 0
	full := &fs.PathError{Op: "write", Path: "x", Err: syscall.ENOSPC}
	err := retry(t.Context(), 8, func() error { n++; return fmt.Errorf("part: %w", full) })
	if n != 1 || !errors.Is(err, syscall.ENOSPC) {
		t.Error(n, "attempts:", err)
	}
	if downloadFailed(&downloadError{false, full}) {
		t.Error("a full disk does not stop the installer")
	}
}

func TestFindCover(t *testing.T) {
	var asked []string
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, filepath.Base(r.URL.Path)[:4])
		w.Header().Set("Last-Modified", time.Unix(1.7e9, 0).UTC().Format(http.TimeFormat))
	}))
	defer srv.Close()
	cat, _ := OpenCatalog(t.TempDir())
	cat.Sheets = map[string][]Sheet{"a": {{Counties: []string{"1404"}}}, "b": {{Counties: []string{"1419", "0418"}}}}
	cat.Cover = map[string]string{"1404": "old", "1419": "old"}
	if err := cat.FindCover(t.Context(), &Client{HTTP: srv.Client(), Cover: srv.URL + "/"}, []string{"1404"}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(asked)
	if !slices.Equal(asked, []string{"0418", "1404"}) || cat.Cover["1419"] != "old" {
		t.Error("asked for", asked, cat.Cover)
	}
}

func TestCleanTemp(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a[b]*")
	past := time.Now().Add(-2 * time.Hour)
	put := func(name string, when time.Time) string {
		p := filepath.Join(dir, name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(p), 0o755), os.WriteFile(p, nil, 0o644), os.Chtimes(p, when, when)); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gone := []string{put(".tmp-12", past), put("base/32/.tmp-7", past), put("cache/.tmp-8", past), put("cache/work/.tmp-9", past), put("work/.tmp-1", past)}
	stay := []string{put(".tmp-13", time.Now()), put(".tmp-mine", past), put("base/32/30.lpb", past), put("cache/x.zip.part", past), put("notes/.tmp-1", past), put(".export-1", past)}
	unlock, err := Lock(dir)
	if err != nil {
		t.Fatal(err)
	}
	unlock()
	for _, p := range gone {
		if _, err := os.Stat(p); err == nil {
			t.Error("not deleted:", p)
		}
	}
	for _, p := range stay {
		if _, err := os.Stat(p); err != nil {
			t.Error("deleted:", p)
		}
	}
}

// TestLeftovers has two sheets in one tile, and one of them is not on the server at first. The other one must stay in its small
// form, and without its downloads.
func TestLeftovers(t *testing.T) {
	var list []testSheet
	var there atomic.Bool
	var good atomic.Int32 // requests for the good sheet
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var i, surface int
		fmt.Sscanf(filepath.Base(r.URL.Path), "%d_%d", &i, &surface)
		if i == 0 && surface == 1 && !there.Load() {
			http.NotFound(w, r)
			return
		}
		if i == 1 {
			good.Add(1)
		}
		w.Write(list[i].file(surface == 1, true))
	}))
	defer srv.Close()
	m, l := tileSheets(srv.URL, 2)
	b := l[0].b
	b.MinE, b.MaxE = b.MinE+128, b.MaxE+128
	l[1].b, m["1"][0].Bounds = b, b
	list = l
	dir := t.TempDir()
	cat, _ := OpenCatalog(dir)
	cat.Want("k", "K", m, nil, false)
	in := &Installer{Client: &Client{HTTP: srv.Client()}, Catalog: cat, Cache: filepath.Join(dir, "cache")}
	files := func(pattern string) int {
		l, _ := filepath.Glob(filepath.Join(in.Cache, pattern))
		return len(l)
	}
	if err := in.Run(t.Context(), cat.Jobs(nil)); !errors.Is(err, ErrMissing) {
		t.Fatal(err)
	}
	if files("*.*") != 0 || files("work/*.sheet") != 1 {
		t.Error("in the cache:", files("*.*"), "downloads,", files("work/*.sheet"), "sheets")
	}
	if n, err := in.Needs(cat.Jobs(nil)); err != nil || n.Files != 2 {
		t.Error(n, err)
	}
	there.Store(true)
	if err := in.Run(t.Context(), cat.Jobs(nil)); err != nil || len(cat.Tiles) != 1 || good.Load() != 2 {
		t.Error(err, len(cat.Tiles), good.Load())
	}
	if files("*.*") != 0 || files("work/*") != 0 {
		t.Error("files are left after the installation")
	}
}

// TestAhead makes sure that the downloads wait for the builder.
func TestAhead(t *testing.T) {
	old := maxAhead
	maxAhead = 1
	defer func() { maxAhead = old }()
	var list []testSheet
	var done, most atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var i, surface int
		fmt.Sscanf(filepath.Base(r.URL.Path), "%d_%d", &i, &surface)
		if d := int32(i) - done.Load(); d > most.Load() {
			most.Store(d)
		}
		w.Write(list[i].file(surface == 1, true))
	}))
	defer srv.Close()
	m, l := tileSheets(srv.URL, 6)
	list = l
	dir := t.TempDir()
	cat, _ := OpenCatalog(dir)
	cat.Want("k", "K", m, nil, false)
	in := &Installer{Client: &Client{HTTP: srv.Client()}, Catalog: cat, Cache: filepath.Join(dir, "cache"), Observe: func(e Event) {
		if e.Kind == TileDone {
			done.Add(1)
		}
	}}
	if err := in.Run(t.Context(), cat.Jobs(nil)); err != nil || len(cat.Tiles) != 6 {
		t.Fatal(err, len(cat.Tiles))
	}
	if most.Load() > 1 {
		t.Error("a download was", most.Load(), "tiles ahead")
	}
}

func TestNeeds(t *testing.T) {
	m, _ := tileSheets("http://x", 6)
	dir := t.TempDir()
	cat, _ := OpenCatalog(dir)
	cat.Want("k", "K", m, nil, false)
	in := &Installer{Client: &Client{}, Catalog: cat, Cache: filepath.Join(dir, "cache")}
	jobs := cat.Jobs(nil)
	old := maxAhead
	defer func() { maxAhead = old }()
	pair := 2 * Raster{"x.zip", 100, 10}.estimate()
	for _, x := range []struct {
		ahead, disk int64
		keep        bool
	}{
		{0, pair + 5*tileBytes, false},  // one tile and the finished ones
		{1e12, 6 * pair, false},         // everything is there at the start
		{0, 6*pair + 6*tileBytes, true}, // the downloads stay, so the end is the largest moment
	} {
		maxAhead, in.KeepRaw = x.ahead, x.keep
		if n, err := in.Needs(jobs); err != nil || n.Files != 12 || n.Bytes != 6*pair || n.Disk != x.disk {
			t.Errorf("%+v: %+v %v", x, n, err)
		}
	}
}

// TestIndex makes sure that a second question uses the kept answers, and that an update does not.
func TestIndex(t *testing.T) {
	srv := newServer(t)
	var asked atomic.Int32
	count := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		srv.ServeHTTP(w, r)
	}))
	defer count.Close()
	last := [2]int{}
	c := &Client{HTTP: count.Client(), Base: count.URL + "/", Index: filepath.Join(t.TempDir(), "index"), Progress: func(done, total int) { last = [2]int{done, total} }}
	area := ridgeline.Bounds{MinE: cornerE - 300, MinN: cornerN - 300, MaxE: cornerE + 300, MaxN: cornerN + 300}
	first, err := c.Sheets(t.Context(), area)
	if err != nil {
		t.Fatal(err)
	}
	n := asked.Load()
	if n == 0 || last[0] != last[1] || last[1] != int(n) {
		t.Error(n, "questions, progress", last)
	}
	again, err := c.Sheets(t.Context(), area)
	if err != nil || asked.Load() != n || !reflect.DeepEqual(first, again) {
		t.Error("the second answer:", err, asked.Load()-n, "questions", again)
	}
	files, _ := filepath.Glob(filepath.Join(c.Index, "*"))
	old := time.Now().Add(-2 * indexAge)
	for _, f := range files {
		os.Chtimes(f, old, old)
	}
	os.WriteFile(filepath.Join(c.Index, "note.txt"), nil, 0o644)
	cleanIndex(c.Index)
	if l, _ := filepath.Glob(filepath.Join(c.Index, "*")); len(files) != int(n) || len(l) != 1 {
		t.Error(len(files), "answers,", len(l), "files after the cleaning")
	}
	c.Sheets(t.Context(), area)
	c.Fresh = true
	if c.Sheets(t.Context(), area); asked.Load() != 3*n {
		t.Error("an update used the kept answers:", asked.Load(), n)
	}
}
