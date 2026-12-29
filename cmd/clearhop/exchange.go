package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/spf13/cobra"

	"github.com/consi/clearhop/area"
	"github.com/consi/clearhop/gugik"
	"github.com/consi/clearhop/remote"
	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

func (a *app) exportData() *cobra.Command {
	var force bool
	c := &cobra.Command{
		Use:   "export FILE [AREA...]",
		Short: "Write installed data to one file for other users",
		Long: "Export writes the terrain, the obstacles and the land cover to one file (.rlef). Without an area, it writes all installed\n" +
			"data. Other users can import the complete file or only some areas from it, also directly from a web server.\n\n" +
			"The file also has the boundaries and the climate values from the ITU maps. Before you publish it, make sure that you\n" +
			"have the right to do so.",
		Example: "clearhop doctor export mazowieckie.rlef voivodeship:mazowieckie\nclearhop doctor export all.rlef",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			path := args[0]
			if filepath.Ext(path) == "" {
				path += ridgeline.ExportExt
			}
			for _, p := range oldExports(filepath.Dir(path)) {
				fmt.Fprintf(os.Stderr, "%s is the rest of an export that was killed; you can delete it\n", p)
			}
			if _, err := os.Stat(path); err == nil && !force {
				return fmt.Errorf("%s exists; use --force to replace it", path)
			}
			info := ridgeline.ExportInfo{Created: time.Now().UTC().Truncate(time.Second), Program: "clearhop " + version}
			sel, err := codeAreas(args[1:])
			if err != nil {
				return err
			}
			info.Areas = sel
			unlock, err := gugik.Lock(a.data) // the tiles must not change during the export
			if err != nil {
				return err
			}
			defer unlock()
			st, err := a.store()
			if err != nil {
				return err
			}
			defer st.Close()
			m, err := poland.Borders()
			if err != nil {
				return err
			}
			x, err := ridgeline.WriteExport(c.Context(), path, st, m, info)
			if err != nil {
				return err
			}
			if !a.json {
				a.ui.bar(segment{"export", cWater}, segment{path, cGreen}, segment{size(x.Bytes), cDim})
			}
			return a.showExport(x, nil, false)
		},
	}
	c.Flags().BoolVar(&force, "force", false, "replace the file if it exists")
	return c
}

// oldExports finds the temporary files of old exports. They are in a directory of the user, so the program does not delete them.
func oldExports(dir string) (o []string) {
	l, _ := os.ReadDir(dir)
	for _, e := range l {
		if p := filepath.Join(dir, e.Name()); strings.HasPrefix(e.Name(), ".export-") && gugik.Old(p) {
			o = append(o, p)
		}
	}
	return
}

// codeAreas reads areas that have a TERYT code.
func codeAreas(args []string) ([]ridgeline.ExportArea, error) {
	l, err := parseAreas(args)
	if err != nil {
		return nil, err
	}
	var o []ridgeline.ExportArea
	for i, x := range l {
		code, ok := x.Code()
		if !ok {
			return nil, fmt.Errorf("area %q: a circle or a box is not possible here; use a voivodeship, a county, a municipality or poland", args[i])
		}
		o = append(o, ridgeline.ExportArea{Key: x.Key, Name: x.Name, Code: code})
	}
	return o, nil
}

func (a *app) importData() *cobra.Command {
	var peek, noClimate bool
	var parallel int
	c := &cobra.Command{
		Use:   "import FILE|URL [AREA...]",
		Short: "Get data from the export file of another user",
		Long: "Import reads an export file (.rlef) from the disk or from a web server. From a server, it reads only the parts that the\n" +
			"areas need and that are not installed. Without an area, it imports everything in the file.\n\n" +
			"The data goes together with the installed data. If both have a place, the better survey stays. Each part has a checksum,\n" +
			"and a damaged part never reaches the installed data. If the import stops, the same command continues it.\n\n" +
			"With --peek, it shows the contents of the file and the size of each area, but imports nothing. With an area, --peek shows\nthe smaller areas in it.",
		Example: `clearhop doctor import --peek https://example.org/poland.rlef
clearhop doctor import --peek https://example.org/poland.rlef voivodeship:mazowieckie
clearhop doctor import https://example.org/poland.rlef county:1404 county:1419
clearhop doctor import mazowieckie.rlef`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if parallel < 1 || parallel > 16 {
				return errors.New("--jobs must be from 1 to 16")
			}
			sel, err := codeAreas(args[1:])
			if err != nil {
				return err
			}
			src, err := openSource(c.Context(), args[0], !peek)
			if err != nil {
				return err
			}
			defer src.Close()
			x, err := ridgeline.OpenExport(src, src.size)
			if errors.Is(err, ridgeline.ErrNotExport) {
				return fmt.Errorf("cannot read %s: %w\nmake one with \"clearhop doctor export\"; \"clearhop doctor inspect\" shows .lpb files", args[0], err)
			}
			if err != nil {
				return fmt.Errorf("cannot read %s: %w", args[0], err)
			}
			if peek {
				return a.showExport(x, sel, true)
			}
			return a.runImport(c.Context(), args[0], src, x, sel, parallel, noClimate)
		},
	}
	f := c.Flags()
	f.BoolVar(&peek, "peek", false, "only show the contents of the file")
	f.IntVarP(&parallel, "jobs", "j", 4, "tiles to get in parallel, 1 to 16")
	f.BoolVarP(&a.yes, "yes", "y", false, "do not ask")
	f.BoolVar(&noClimate, "no-climate", false, "do not download the ITU maps if the file does not have them")
	return c
}

// source is a local file or a file on a web server.
type source struct {
	io.ReaderAt
	size   int64
	remote *remote.File
	close  func()
}

func (s *source) Close() { s.close() }

// openSource opens a file or an address. If the server can send only complete files, the program downloads the file, but only if
// the value whole permits it.
func openSource(ctx context.Context, name string, whole bool) (*source, error) {
	if u, err := url.Parse(name); err != nil || u.Scheme != "http" && u.Scheme != "https" {
		f, err := os.Open(name)
		if err != nil {
			return nil, err
		}
		i, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		return &source{ReaderAt: f, size: i.Size(), close: func() { f.Close() }}, nil
	}
	f, err := remote.Open(ctx, http.DefaultClient, name)
	if err == nil {
		return &source{ReaderAt: f, size: f.Size(), remote: f, close: func() {}}, nil
	}
	if !errors.Is(err, remote.ErrNoRanges) {
		return nil, err
	}
	if !whole {
		return nil, fmt.Errorf("%w, so a look at the contents needs the complete file; download it first", err)
	}
	fmt.Fprintln(os.Stderr, "The server can send only the complete file.")
	t, err := os.CreateTemp("", "clearhop-*"+ridgeline.ExportExt)
	if err != nil {
		return nil, err
	}
	n, err := remote.Download(ctx, http.DefaultClient, name, t)
	s := &source{ReaderAt: t, size: n, close: func() { t.Close(); os.Remove(t.Name()) }}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

// contentRow is the content of an export file for one area.
type contentRow struct {
	Key     string  `json:"area"`
	Name    string  `json:"name"`
	Covered float64 `json:"covered"`
	Bytes   int64   `json:"bytes"`
}

// contents adds up the municipalities of a file. The areas have the given number of digits in their codes.
func contents(x *ridgeline.ExportFile, in []ridgeline.ExportArea, digits int) ([]contentRow, error) {
	m, err := area.Poland()
	if err != nil {
		return nil, err
	}
	kind := map[int]string{2: "voivodeship:", 4: "county:", 6: "municipality:"}[digits]
	var o []contentRow
	have, total, last := 0, 0, ""
	flush := func() {
		if last == "" {
			return
		}
		name := last
		if l := m.Search(last); len(l) > 0 {
			name = l[0].Name
		}
		r := contentRow{Key: kind + last, Name: name, Covered: float64(have) / float64(max(1, total))}
		for _, p := range x.Select([]string{last}, nil) {
			r.Bytes += p.Bytes
		}
		o = append(o, r)
	}
	for _, u := range x.Units {
		if len(in) > 0 && !slices.ContainsFunc(in, func(a ridgeline.ExportArea) bool { return strings.HasPrefix(u.Code, a.Code) }) {
			continue
		}
		if c := u.Code[:digits]; c != last {
			flush()
			have, total, last = 0, 0, c
		}
		have += u.Blocks
		total += u.Total
	}
	flush()
	return o, nil
}

// showExport describes an export file.
func (a *app) showExport(x *ridgeline.ExportFile, in []ridgeline.ExportArea, title bool) error {
	digits := 6
	for _, d := range []int{6, 4, 2} { // the smallest areas that fit on a screen
		n := map[string]bool{}
		for _, u := range x.Units {
			if len(in) == 0 || slices.ContainsFunc(in, func(a ridgeline.ExportArea) bool { return strings.HasPrefix(u.Code, a.Code) }) {
				n[u.Code[:d]] = true
			}
		}
		if len(n) == 0 {
			return errors.New("the file has no data for this area")
		}
		if digits = d; len(n) <= 45 {
			break
		}
	}
	rows, err := contents(x, in, digits)
	if err != nil {
		return err
	}
	if a.json {
		return writeJSON(os.Stdout, map[string]any{"id": x.ID, "bytes": x.Bytes, "info": x.Info, "files": x.Files(), "contents": rows})
	}
	if title {
		a.ui.bar(segment{"export file", cWater}, segment{x.Info.Created.Local().Format("2006-01-02 15:04"), cGreen}, segment{size(x.Bytes), cDim}, segment{x.ID, cDim})
	}
	var t [][]string
	for _, r := range rows {
		t = append(t, []string{r.Key, r.Name, percent(r.Covered), size(r.Bytes)})
	}
	a.ui.table([]string{"Area", "Name", "Covered", "Download"}, t, 2, 3)
	if l := x.Files(); len(l) > 0 {
		a.ui.println(dim("Also in the file: " + strings.Join(l, ", ")))
	}
	for _, n := range x.Info.Notices {
		a.ui.println(dim("Data: " + n))
	}
	return nil
}

func (a *app) runImport(ctx context.Context, name string, src *source, x *ridgeline.ExportFile, sel []ridgeline.ExportArea, parallel int, noClimate bool) error {
	unlock, err := gugik.Lock(a.data)
	if err != nil {
		return err
	}
	defer unlock()
	cat, err := gugik.OpenCatalog(a.data)
	if err != nil {
		return err
	}
	if len(sel) == 0 {
		if sel = x.Info.Areas; len(sel) == 0 {
			sel = []ridgeline.ExportArea{{Key: "poland", Name: "Poland"}}
		}
	}
	var codes []string
	need := map[ridgeline.TileID][]string{} // areas of each tile
	total := map[string]int{}
	for _, s := range sel {
		parts := x.Select([]string{s.Code}, nil)
		if len(parts) == 0 {
			return fmt.Errorf("the file has no data for %s; see \"clearhop doctor import --peek %s\"", s.Name, name)
		}
		codes = append(codes, s.Code)
		total[s.Key] = len(parts)
		for _, p := range parts {
			need[p.ID] = append(need[p.ID], s.Key)
		}
	}
	tiles := map[ridgeline.TileID]bool{}
	for id := range need {
		tiles[id] = true
	}
	if err := dropTiles(ctx, cat, tiles); err != nil {
		return err
	}
	parts := x.Select(codes, cat.Installed)
	bytes := int64(0)
	open := map[ridgeline.TileID]bool{}
	for _, p := range parts {
		bytes += p.Bytes
		open[p.ID] = true
	}
	var names []string
	for _, s := range sel {
		names = append(names, s.Name)
	}
	if !a.json {
		a.ui.bar(segment{"import", cWater}, segment{strings.Join(names, ", "), cGreen}, segment{fmt.Sprintf("%s, %s to read of %s", plural(len(parts), "tile"), size(bytes), size(x.Bytes)), cYellow}, segment{"from " + x.Info.Created.Local().Format("2006-01-02"), cDim})
	}
	if len(parts) > 0 && !a.yes {
		if ok, err := confirm(ctx, "Continue?"); err != nil || !ok {
			return errors.Join(err, errors.New("stopped; nothing was changed"))
		}
	}
	file := name
	if src.remote == nil {
		if p, err := filepath.Abs(name); err == nil {
			file = p
		}
	}
	for _, s := range sel {
		e := gugik.ImportEntry{File: file, ID: x.ID, Created: x.Info.Created, Code: s.Code, Total: total[s.Key]}
		for id, keys := range need {
			if !open[id] && slices.Contains(keys, s.Key) {
				e.Tiles = append(e.Tiles, id.String())
			}
		}
		slices.Sort(e.Tiles)
		cat.AddImport(s.Key, s.Name, e)
	}
	if err := errors.Join(a.writeSideFiles(), cat.Save()); err != nil {
		return err
	}
	start := time.Now()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var mu sync.Mutex
	var wg sync.WaitGroup
	var done, changed atomic.Int64
	ch := make(chan ridgeline.TilePart)
	for range parallel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for p := range ch {
				d, err := x.ReadTile(ctx, p)
				n := 0
				if err == nil {
					n, err = cat.MergeTile(ctx, p.ID, d, p.Segments, need[p.ID], &mu)
				}
				if err != nil {
					cancel(fmt.Errorf("tile %v: %w", p.ID, err))
					return
				}
				changed.Add(int64(n))
				if k := done.Add(1); a.ui.tty && !a.json {
					fmt.Fprintf(os.Stderr, "\r%d/%d tiles ", k, len(parts))
				}
			}
		}()
	}
loop:
	for _, p := range parts {
		select {
		case ch <- p:
		case <-ctx.Done():
			break loop
		}
	}
	close(ch)
	wg.Wait()
	if a.ui.tty && !a.json {
		fmt.Fprint(os.Stderr, "\r\033[K")
	}
	if err := context.Cause(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "Stopped. The same command continues the import.")
		}
		return err
	}
	climate := filepath.Join(a.data, ridgeline.ClimateFile)
	if _, err := os.Stat(climate); errors.Is(err, os.ErrNotExist) {
		switch b, err := x.File(ridgeline.ClimateFile); {
		case err == nil:
			if _, err := ridgeline.ParseClimate(b); err != nil {
				return err
			}
			if err := ridgeline.WriteFileAtomic(climate, b); err != nil {
				return err
			}
			noClimate = true
		case !errors.Is(err, ridgeline.ErrNoData):
			return err
		}
	} else {
		noClimate = true
	}
	if !noClimate {
		if err := a.getClimate(ctx, nil); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintln(os.Stderr, "No climate data:", err)
		}
	}
	read := bytes
	if src.remote != nil {
		read = src.remote.Received()
	}
	if a.json {
		return writeJSON(os.Stdout, map[string]any{"tiles": len(parts), "read_bytes": read, "file_bytes": x.Bytes, "seconds": time.Since(start).Seconds()})
	}
	s := []segment{{"done", cGreen}, {plural(len(parts), "tile"), cWater}, {size(read) + " read", cDim}}
	if src.remote != nil {
		s = append(s, segment{plural(int(src.remote.Requests()), "request"), cDim})
	}
	a.ui.bar(append(s, segment{time.Since(start).Round(100 * time.Millisecond).String(), cDim})...)
	return nil
}
