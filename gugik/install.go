package gugik

import (
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/consi/clearhop/remote"
	"github.com/consi/clearhop/ridgeline"
)

// Event reports progress. The installer calls the observer from several goroutines.
type Event struct {
	Kind  EventKind
	Name  string
	Bytes int64 // bytes since the last event (Received) or size of the result
	Err   error
}

// EventKind is the type of an Event.
type EventKind uint8

const (
	Received   EventKind = iota // part of a file arrived
	FileDone                    // a file is complete, or was in the cache
	Retrying                    // a download failed and starts again
	TileStart                   // a tile is being built
	TileDone                    // a tile is on disk and checked
	TileGone                    // a tile was deleted
	TileFailed                  // a tile was not built; the installer continues with the next tile
)

// Installer executes the work from Catalog.Jobs.
type Installer struct {
	Client  *Client
	Catalog *Catalog
	Cache   string            // directory for downloads
	Jobs    int               // parallel downloads, default 8
	KeepRaw bool              // keep downloads after the tiles are complete
	Force   func(*Sheet) bool // as in Catalog.Jobs, for tiles that need a new plan
	Observe func(Event)
}

func (in *Installer) event(e Event) {
	if in.Observe != nil {
		in.Observe(e)
	}
}
func (in *Installer) file(r Raster) string { return filepath.Join(in.Cache, path.Base(r.URL)) }

// cover returns the download of a land cover package. The date in the name keeps old and new packages apart.
func (in *Installer) cover(county, date string) (url, file string) {
	return in.Client.coverURL(county), filepath.Join(in.Cache, "bdot10k_"+county+"_"+date+".zip")
}

// dem returns the download of a part of the global model.
func (in *Installer) dem(c demCell) (url, file string) {
	return in.Client.DEM + c.name() + "/" + c.name() + ".tif", filepath.Join(in.Cache, c.name()+".tif")
}

// extra returns all downloads of a job that are not sheets.
func (in *Installer) extra(j TileJob) (o []download, err error) {
	for k, v := range j.Cover {
		u, f := in.cover(k, v)
		o = append(o, download{url: u, file: f, size: 25e6})
	}
	if j.margin != nil && !j.Recover {
		cells, err := j.margin.cells()
		if err != nil {
			return nil, err
		}
		for _, c := range cells {
			u, f := in.dem(c)
			o = append(o, download{url: u, file: f, size: 30e6, optional: c.sea()})
		}
	}
	return o, nil
}

type download struct {
	url, file string
	size      int64 // estimate
	optional  bool  // if the server does not have the file, write an empty file
}

func (in *Installer) work(s *Sheet) string {
	return filepath.Join(in.Cache, "work", fmt.Sprintf("%08x.sheet", crc32.ChecksumIEEE([]byte(s.Key()+s.Terrain.URL+s.Surface.URL))))
}

// maxAhead limits the files that wait on the disk for later tiles, in bytes. Without a limit, a fast connection fills the disk if
// the builder is slow. The files of the tile in work do not count, so the builder always gets them.
var maxAhead int64 = 8e9

// tileBytes is a usual size of a tile with its overviews.
const tileBytes = 5e6

// workBytes is the size of the work file of a sheet, see convertSheet.
func workBytes(s *Sheet) int64 {
	return int64(8 * (s.Bounds.MaxE - s.Bounds.MinE) * (s.Bounds.MaxN - s.Bounds.MinN))
}

// Needs is the work of some jobs, in numbers. The index does not contain sizes, so the sizes are estimates from typical values.
type Needs struct {
	Files int   // files to download
	Bytes int64 // their size
	Disk  int64 // the free space that the work needs at its largest moment
}

// Needs examines which files the jobs still have to download.
func (in *Installer) Needs(jobs []TileJob) (o Needs, err error) {
	there := func(file string) bool { _, err := os.Stat(file); return err == nil }
	type use struct {
		last      int // the last job with this file
		raw, work int64
	}
	uses := map[string]*use{}
	keys := make([][]string, len(jobs))
	seen := map[string]bool{}
	add := func(i int, key string, work int64, list ...download) {
		keys[i] = append(keys[i], key)
		if u := uses[key]; u != nil {
			u.last = i
			return
		}
		u := &use{last: i, work: work}
		for _, d := range list {
			if !there(d.file) && !seen[d.url] {
				o.Files++
				u.raw += d.size
			}
			seen[d.url] = true
		}
		o.Bytes += u.raw
		uses[key] = u
	}
	for i, j := range jobs {
		for _, s := range j.Need {
			if there(in.work(s)) {
				continue
			}
			add(i, s.Key(), workBytes(s), in.rasters(s)...)
		}
		l, err := in.extra(j)
		if err != nil {
			return o, err
		}
		for _, d := range l {
			add(i, d.file, 0, d)
		}
	}
	// held is on the disk before a job, and later is not downloaded before it.
	held, later := int64(0), o.Bytes
	first := map[string]bool{}
	for i, j := range jobs {
		now := held
		for _, k := range keys[i] {
			if u := uses[k]; !first[k] {
				later -= u.raw
				if in.KeepRaw {
					now += u.raw + u.work
				} else {
					now += max(u.raw, u.work)
				}
			}
		}
		o.Disk = max(o.Disk, now+min(later, maxAhead))
		for _, k := range keys[i] {
			u := uses[k]
			after := u.work
			if after == 0 || in.KeepRaw {
				after += u.raw
			}
			if !first[k] {
				first[k] = true
				held += after
			}
			if u.last == i {
				if in.KeepRaw {
					held -= u.work
				} else {
					held -= after
				}
			}
		}
		if !j.Delete {
			held += tileBytes
		}
	}
	o.Disk = max(o.Disk, held)
	return o, nil
}

// rasters returns the two downloads of a sheet.
func (in *Installer) rasters(s *Sheet) []download {
	return []download{{url: s.Terrain.URL, file: in.file(s.Terrain), size: s.Terrain.estimate()}, {url: s.Surface.URL, file: in.file(s.Surface), size: s.Surface.estimate()}}
}

func (r Raster) estimate() int64 {
	n := 35e6
	if path.Ext(r.URL) == ".zip" {
		n = 16e6
	}
	k := 100 / float64(max(r.StepCM, 1))
	return int64(n * k * k)
}

// maxFailures is the number of tiles in sequence that can fail before Run stops, if the server does not work. A file that is
// damaged or not there does not count, because it says nothing about the other files.
const maxFailures = 3

// Run downloads, converts and builds. Each finished tile is recorded at once, so it is safe to stop at any time. If the files of
// a tile are not available, Run continues with the next tile and returns the errors at the end.
func (in *Installer) Run(ctx context.Context, jobs []TileJob) error {
	if err := os.MkdirAll(filepath.Join(in.Cache, "work"), 0o755); err != nil {
		return err
	}
	outer := ctx
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	left := map[string]int{} // how many jobs still use a sheet or another file
	others := make([][]download, len(jobs))
	for i, j := range jobs {
		var err error
		if others[i], err = in.extra(j); err != nil {
			return err
		}
		for _, d := range others[i] {
			left[d.file]++
		}
		for _, s := range j.Need {
			left[s.Key()]++
		}
	}
	// Downloads run ahead of the builder, in tile order. The builder waits for the files of its tile.
	type fetch struct {
		done chan struct{}
		err  error
	}
	files := map[string]*fetch{}
	type item struct {
		download
		tile int // the first job that needs it
	}
	var order []item
	add := func(i int, d download) {
		if files[d.url] == nil {
			files[d.url] = &fetch{done: make(chan struct{})}
			order = append(order, item{d, i})
		}
	}
	for i, j := range jobs {
		for _, s := range j.Need {
			if _, err := os.Stat(in.work(s)); err == nil {
				continue
			}
			for _, d := range in.rasters(s) {
				add(i, d)
			}
		}
		for _, d := range others[i] {
			add(i, d)
		}
	}
	n := in.Jobs
	if n <= 0 {
		n = 8
	}
	ch := make(chan download)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel(nil)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for r := range ch {
				f := files[r.url]
				f.err = in.download(ctx, r)
				close(f.done)
			}
		}()
	}
	now := make(chan int) // the job that the builder starts
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(ch)
		cur, ahead := 0, int64(0)
		sent := make([]int64, len(jobs)) // bytes for each job that the builder did not start
		start := func(i int) {
			for ; cur < i; cur++ {
				ahead -= sent[cur+1]
			}
		}
		for _, r := range order {
			for r.tile > cur && ahead > 0 && ahead+r.size > maxAhead {
				select {
				case i := <-now:
					start(i)
				case <-ctx.Done():
					return
				}
			}
			for wait := true; wait; {
				select {
				case i := <-now:
					start(i)
				case ch <- r.download:
					wait = false
				case <-ctx.Done():
					return
				}
			}
			if r.tile > cur {
				sent[r.tile] += r.size
				ahead += r.size
			}
		}
		for {
			select {
			case <-now:
			case <-ctx.Done():
				return
			}
		}
	}()
	wait := func(url string) error {
		f := files[url]
		if f == nil {
			return nil
		}
		select {
		case <-f.done:
			return f.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	tile := func(i int, j TileJob) error {
		if err := in.convert(ctx, j.Need, wait); err != nil {
			return fmt.Errorf("tile %v: %w", j.ID, err)
		}
		for _, d := range others[i] {
			if err := wait(d.url); err != nil {
				return fmt.Errorf("tile %v: %w", j.ID, err)
			}
		}
		in.event(Event{Kind: TileStart, Name: j.ID.String()})
		unlock, err := in.Catalog.lockTile(ctx, j.ID)
		if err != nil {
			return err
		}
		defer unlock()
		if err := in.Catalog.check(&j); err != nil {
			return err
		}
		size, err := in.build(ctx, j)
		if err != nil {
			return fmt.Errorf("tile %v: %w", j.ID, err)
		}
		in.event(Event{Kind: TileDone, Name: j.ID.String(), Bytes: int64(size)})
		return nil
	}
	// release deletes the files that no later job needs. After a failure, the converted sheets stay for the next run, because
	// they are smaller than the downloads.
	release := func(i int, j TileJob, built bool) {
		for _, d := range others[i] {
			if left[d.file]--; left[d.file] == 0 && !in.KeepRaw {
				wait(d.url) // after a failure, the download can still be in work
				os.Remove(d.file)
			}
		}
		for _, s := range j.Need {
			if left[s.Key()]--; left[s.Key()] > 0 {
				continue
			}
			if built {
				os.Remove(in.work(s))
			}
			if !in.KeepRaw {
				in.dropRaw(s)
			}
		}
	}
	moved := map[ridgeline.TileID]bool{} // tiles that an import changed after the plan
	remove := func(j TileJob) error {
		unlock, err := in.Catalog.lockTile(ctx, j.ID)
		if err != nil {
			return err
		}
		defer unlock()
		if err := in.Catalog.check(&j); err != nil {
			return err
		}
		if err := os.Remove(j.ID.Path(in.Catalog.dir)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		delete(in.Catalog.Tiles, j.ID.String())
		return in.Catalog.Save()
	}
	var failed failures
	inRow := 0
	for i, j := range jobs {
		select {
		case now <- i:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
		if j.Delete {
			if err := remove(j); errors.Is(err, errMoved) {
				moved[j.ID] = true
				continue
			} else if err != nil {
				return err
			}
			in.event(Event{Kind: TileGone, Name: j.ID.String()})
			continue
		}
		if err := tile(i, j); err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if errors.Is(err, errMoved) {
				moved[j.ID] = true
				release(i, j, false)
				continue
			}
			if !downloadFailed(err) {
				return errors.Join(failed.err(), err)
			}
			in.event(Event{Kind: TileFailed, Name: j.ID.String(), Err: err})
			failed = append(failed, err)
			if inRow++; fileFailed(err) {
				inRow = 0
			}
			if inRow == maxFailures {
				return fmt.Errorf("the downloads do not work: %w", failed.err())
			}
			release(i, j, false)
			continue
		}
		inRow = 0
		release(i, j, true)
	}
	if len(moved) > 0 {
		cancel(nil) // the downloads of this plan are complete
		wg.Wait()
		return errors.Join(failed.err(), in.Run(outer, slices.DeleteFunc(in.Catalog.Jobs(in.Force), func(j TileJob) bool { return !moved[j.ID] })))
	}
	return failed.err()
}

// failures are the errors of the tiles that Run did not build.
type failures []error

// err joins the errors. It shows only the first ones, because a large area can have hundreds.
func (f failures) err() error {
	const show = 5
	if len(f) <= show {
		return errors.Join(f...)
	}
	return errors.Join(append(slices.Clone(f[:show]), fmt.Errorf("%d more tiles were not built", len(f)-show))...)
}

// downloadError is a failed download, or a downloaded file that is damaged.
type downloadError struct {
	file bool // the cause is this file, not the connection
	err  error
}

func (e *downloadError) Error() string { return e.err.Error() }
func (e *downloadError) Unwrap() error { return e.err }

func downloadFailed(err error) bool {
	_, ok := errors.AsType[*downloadError](err)
	return ok && !remote.LocalError(err)
}
func fileFailed(err error) bool {
	e, ok := errors.AsType[*downloadError](err)
	return ok && e.file
}

// badFile deletes a downloaded file that a reader refused, so that the next run gets it again. An error of the disk says nothing
// about the content, so the file stays then.
func badFile(path string, err error) error {
	if remote.LocalError(err) {
		return err
	}
	if e := os.Remove(path); e != nil && !errors.Is(e, os.ErrNotExist) {
		return errors.Join(err, e)
	}
	return &downloadError{true, fmt.Errorf("%w; the damaged file was deleted, and the next run downloads it again", err)}
}

// dropRaw deletes the downloads of a sheet.
func (in *Installer) dropRaw(s *Sheet) {
	os.Remove(in.file(s.Terrain))
	os.Remove(in.file(s.Surface))
}

// convert makes the work files of some sheets and deletes the downloads of each finished sheet. If a file is not available or
// damaged, it converts the other sheets and then returns the error, so the next run needs only the missing files.
func (in *Installer) convert(ctx context.Context, need []*Sheet, wait func(url string) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	sem := make(chan struct{}, max(1, min(4, runtime.GOMAXPROCS(0)/2)))
	bad := make([]error, len(need))
	var wg sync.WaitGroup
	for i, s := range need {
		if _, err := os.Stat(in.work(s)); err == nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := errors.Join(wait(s.Terrain.URL), wait(s.Surface.URL))
			if err == nil {
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
					return
				}
				if ctx.Err() != nil {
					return
				}
				err = convertSheet(s, in.file(s.Terrain), in.file(s.Surface), in.work(s))
			}
			switch {
			case err == nil:
				if !in.KeepRaw {
					in.dropRaw(s)
				}
			case downloadFailed(err):
				bad[i] = err
			default:
				cancel(err)
			}
		}()
	}
	wg.Wait()
	if err := context.Cause(ctx); err != nil {
		return err
	}
	var first error
	for _, err := range bad { // a problem of the connection is more important than one of a file, see maxFailures
		if err != nil && (first == nil || fileFailed(first) && !fileFailed(err)) {
			first = err
		}
	}
	return first
}

// build makes a tile, checks it against the source data and puts it in place.
func (in *Installer) build(ctx context.Context, j TileJob) (int, error) {
	old := in.Catalog.Tiles[j.ID.String()]
	var base []byte
	var err error
	if !j.Fresh {
		if base, err = os.ReadFile(j.ID.Path(in.Catalog.dir)); err != nil {
			return 0, err
		}
	}
	var d []byte
	var bands []ridgeline.Section
	if j.Recover {
		d = base
	} else {
		var trees ridgeline.Section
		if d, trees, err = in.heights(ctx, j, base); err != nil {
			return 0, err
		}
		bands = append(bands, trees)
	}
	if len(j.Cover) > 0 {
		var l LandCover
		for k, v := range j.Cover {
			_, f := in.cover(k, v)
			if err := l.Add(f); err != nil {
				return 0, badFile(f, err)
			}
		}
		s, err := coverBand(l.Raster(j.ID), base, j.held)
		if err != nil {
			return 0, err
		}
		bands = append(bands, s)
	}
	if d, err = ridgeline.ReplaceBands(d, bands...); err != nil {
		return 0, err
	}
	if _, err := ridgeline.VerifyBytes(ctx, d, true); err != nil {
		return 0, fmt.Errorf("self-check: %w", err)
	}
	if err := ridgeline.WriteTile(in.Catalog.dir, j.ID, d); err != nil {
		return 0, err
	}
	e := TileEntry{Surveys: old.Surveys, Cover: j.Cover, Bytes: len(d), CRC: crc32.ChecksumIEEE(d), Margin: old.Margin, Imported: j.keep, Built: time.Now().UTC().Truncate(time.Second)}
	if !j.Recover {
		e.Surveys = map[string]Sheet{}
		if e.Margin = ""; j.margin != nil {
			e.Margin = marginData
		}
		for _, s := range j.Want {
			e.Surveys[s.Key()] = *s
		}
	}
	in.Catalog.Tiles[j.ID.String()] = e
	return len(d), in.Catalog.Save()
}

// heights encodes the terrain, the obstacles and the tree density. The blocks that do not change come from base.
func (in *Installer) heights(ctx context.Context, j TileJob, base []byte) (d []byte, trees ridgeline.Section, err error) {
	var open []*sheetRaster
	defer func() {
		for _, r := range open {
			r.close()
		}
	}()
	var outer *marginRaster
	if j.margin != nil {
		if outer, err = j.margin.raster(func(c demCell) (*demTile, error) {
			_, f := in.dem(c)
			d, err := readDEM(f)
			if err != nil {
				err = badFile(f, err)
			}
			return d, err
		}); err != nil {
			return nil, trees, err
		}
	}
	m, err := newMosaic(j.ID, j.Need, func(s *Sheet) (*sheetRaster, error) {
		r, err := openSheet(in.work(s))
		if err == nil {
			open = append(open, r)
		}
		return r, err
	}, outer)
	if err != nil {
		return nil, trees, err
	}
	spec := ridgeline.TileSpec{ID: j.ID, Sources: m.sources(), CellSource: m.label, Base: base}
	var skip []bool
	if base != nil {
		spec.Keep = ridgeline.KeepMask(j.Changed, j.Cleared)
		skip = make([]bool, len(spec.Keep))
		for k := range skip {
			skip[k] = spec.Keep[k] || j.Cleared[k]
		}
	}
	if d, _, err = ridgeline.EncodeTile(ctx, spec, m); err != nil {
		return nil, trees, err
	}
	if err = ridgeline.CompareRaster(ctx, d, m, skip); err != nil {
		return nil, trees, fmt.Errorf("self-check: %w", err)
	}
	trees, err = m.trees(ctx, d, base, spec.Keep)
	return d, trees, err
}

// download gets one file. It continues a partial file, and it gives up on a connection that is silent for stallLimit.
func (in *Installer) download(ctx context.Context, d download) error {
	url, dst := d.url, d.file
	name := filepath.Base(dst)
	if _, err := os.Stat(dst); err == nil {
		in.event(Event{Kind: FileDone, Name: name})
		return nil
	}
	err := retry(ctx, 8, func() error {
		err := in.attempt(ctx, url, dst)
		if err != nil && ctx.Err() == nil {
			in.event(Event{Kind: Retrying, Name: name, Err: err})
		}
		return err
	})
	if d.optional && errors.Is(err, ErrMissing) {
		err = ridgeline.WriteFileAtomic(dst, nil)
	}
	if err != nil {
		s, ok := errors.AsType[*statusError](err)
		return &downloadError{ok && s.final(), fmt.Errorf("download %s: %w", url, err)}
	}
	in.event(Event{Kind: FileDone, Name: name})
	return nil
}

// stallLimit is the longest time without data. The server can need more than a minute for the start of an answer.
var stallLimit = 90 * time.Second

func (in *Installer) attempt(ctx context.Context, url, dst string) error {
	part := dst + ".part"
	f, err := os.OpenFile(part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close() // a second Close after success does no harm
	have, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", userAgent)
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	res, err := remote.Do(in.Client.HTTP, req, stallLimit)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusOK:
		have = 0
		if err := f.Truncate(0); err != nil {
			return err
		}
		f.Seek(0, io.SeekStart)
	case res.StatusCode == http.StatusPartialContent && have > 0:
	case res.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		os.Remove(part) // the partial file is not correct; the next attempt starts from zero
		return fmt.Errorf("cannot continue %s", part)
	default:
		if have == 0 {
			os.Remove(part)
		}
		return &statusError{res.StatusCode, url}
	}
	buf := make([]byte, 256<<10)
	got := have
	for {
		n, err := res.Body.Read(buf)
		if n > 0 {
			if _, err := f.Write(buf[:n]); err != nil {
				return err
			}
			got += int64(n)
			in.event(Event{Kind: Received, Name: filepath.Base(dst), Bytes: int64(n)})
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if want := have + res.ContentLength; res.ContentLength >= 0 && got != want {
		return fmt.Errorf("got %d of %d bytes", got, want)
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(part, dst)
}
