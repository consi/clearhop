package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/muesli/cancelreader"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/consi/clearhop/gugik"
	"github.com/consi/clearhop/ridgeline"
)

type fetchFlags struct {
	cache   string
	jobs    int
	dry     bool
	keepRaw bool
	noClim  bool
}

func (f *fetchFlags) add(a *app, c *cobra.Command) {
	c.Flags().StringVar(&f.cache, "cache", "", "directory for downloads (default DATA/cache)")
	c.Flags().IntVarP(&f.jobs, "jobs", "j", 8, "parallel downloads, 1 to 16")
	c.Flags().BoolVarP(&f.dry, "dry-run", "n", false, "show the work, but do not change anything")
	c.Flags().BoolVar(&f.noClim, "no-climate", false, "do not get the ITU maps, also when they are missing")
	c.Flags().BoolVar(&f.keepRaw, "keep-raw", false, "keep the original files")
	c.Flags().BoolVarP(&a.yes, "yes", "y", false, "do not ask")
}

func (a *app) fetch() *cobra.Command {
	var f fetchFlags
	var force bool
	c := &cobra.Command{
		Use:   "fetch AREA...",
		Short: "Get the map data for an area",
		Long:  "Fetch finds the best survey for each map sheet, downloads it from GUGiK and builds the tiles. You can stop it at any\ntime. The same command continues the work.",
		Example: `clearhop doctor fetch county:1404
clearhop doctor fetch voivodeship:mazowieckie --dry-run
clearhop doctor fetch 52.43,19.46+15km --yes
clearhop doctor fetch poland`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return a.change(c.Context(), f, func(ctx context.Context, cat *gugik.Catalog, cl *gugik.Client) (func(*gugik.Sheet) bool, error) {
				ids, err := a.want(ctx, cat, cl, args, force)
				if err != nil || !force {
					return nil, err
				}
				if err := dropDamaged(ctx, cat, args); err != nil {
					return nil, err
				}
				return func(s *gugik.Sheet) bool { return ids[s.ID] }, nil
			})
		},
	}
	f.add(a, c)
	c.Flags().BoolVar(&force, "force", false, "download and build again, also when the data is complete")
	return c
}

func (a *app) update() *cobra.Command {
	var f fetchFlags
	var resume bool
	c := &cobra.Command{
		Use:   "update [AREA...]",
		Short: "Replace old surveys with new ones",
		Long:  "Update asks GUGiK for newer surveys and land cover. Without an argument, it updates all installed areas.",
		RunE: func(c *cobra.Command, args []string) error {
			return a.change(c.Context(), f, func(ctx context.Context, cat *gugik.Catalog, cl *gugik.Client) (func(*gugik.Sheet) bool, error) {
				if resume {
					return nil, nil
				}
				if len(args) == 0 {
					for _, x := range cat.Areas {
						if x.Import != nil {
							fmt.Fprintf(os.Stderr, "%s came from %s; import a newer file to update it\n", x.Name, x.Import.File)
							continue
						}
						args = append(args, x.Key)
					}
				}
				_, err := a.want(ctx, cat, cl, args, true)
				return nil, err
			})
		},
	}
	f.add(a, c)
	c.Flags().BoolVar(&resume, "resume", false, "only complete the work that was interrupted")
	return c
}

func (a *app) remove() *cobra.Command {
	var f fetchFlags
	c := &cobra.Command{
		Use:     "remove AREA...",
		Aliases: []string{"rm"},
		Short:   "Delete the data of an area",
		Long:    "Remove deletes the data that no other installed area uses. At the edge of a remaining area, it can be necessary to\ndownload a few sheets again.",
		Args:    cobra.MinimumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			return a.change(c.Context(), f, func(_ context.Context, cat *gugik.Catalog, _ *gugik.Client) (func(*gugik.Sheet) bool, error) {
				l, err := parseAreas(args)
				if err != nil {
					return nil, err
				}
				for _, x := range l {
					if !cat.Drop(x.Key) {
						var have []string
						for _, y := range cat.Areas {
							have = append(have, y.Key)
						}
						return nil, fmt.Errorf("%s is not installed; installed areas: %s", x.Key, strings.Join(have, ", "))
					}
				}
				return nil, nil
			})
		},
	}
	f.add(a, c)
	return c
}

// dropDamaged removes the damaged tiles of some areas from the catalog and tells the user about it. The areas are in the catalog.
func dropDamaged(ctx context.Context, cat *gugik.Catalog, args []string) error {
	areas, err := parseAreas(args)
	if err != nil {
		return err
	}
	tiles := map[ridgeline.TileID]bool{}
	for _, x := range areas {
		maps.Copy(tiles, cat.TilesOf(x.Key))
	}
	return dropTiles(ctx, cat, tiles)
}

func dropTiles(ctx context.Context, cat *gugik.Catalog, tiles map[ridgeline.TileID]bool) error {
	l, err := cat.DropDamaged(ctx, tiles)
	for _, id := range l {
		fmt.Fprintf(os.Stderr, "Tile %v is damaged, so it gets new data\n", id)
	}
	return err
}

// want finds the sheets of the areas and adds them to the catalog. It returns their numbers.
func (a *app) want(ctx context.Context, cat *gugik.Catalog, cl *gugik.Client, args []string, update bool) (map[string]bool, error) {
	areas, err := parseAreas(args)
	if err != nil {
		return nil, err
	}
	cl.Fresh = update
	ids := map[string]bool{}
	var counties []string // to ask again
	for _, x := range areas {
		end := a.count(cl, "Reading the sheet index for "+x.Name)
		all, err := cl.Sheets(ctx, x.Bounds)
		end()
		if err != nil {
			return nil, err
		}
		pick := map[string][]gugik.Sheet{}
		for id, l := range all {
			if x.Touches(l[0].Bounds) {
				pick[id] = gugik.Choose(l)
				ids[id] = true
			}
		}
		if len(pick) == 0 {
			return nil, fmt.Errorf("GUGiK has no lidar data for %s", x.Name)
		}
		margin, err := gugik.MarginTiles(x.Bounds)
		if err != nil {
			return nil, err
		}
		cat.Want(x.Key, x.Name, pick, margin, update)
		if update {
			counties = append(counties, gugik.Counties(pick)...)
		}
	}
	end := a.count(cl, "Reading the dates of the land cover")
	defer end()
	return ids, cat.FindCover(ctx, cl, counties)
}

// rate is the usual speed of the GUGiK server with several connections, in bytes per second.
const rate = 1.0e6

// change locks the data, lets edit change the catalog, shows the work, asks, and does the work.
func (a *app) change(ctx context.Context, f fetchFlags, edit func(context.Context, *gugik.Catalog, *gugik.Client) (func(*gugik.Sheet) bool, error)) error {
	if f.jobs < 1 || f.jobs > 16 {
		return errors.New("--jobs must be from 1 to 16")
	}
	if !f.dry {
		unlock, err := gugik.Share(a.data)
		if err != nil {
			return err
		}
		defer unlock()
		if unlock, err = gugik.LockFetch(a.data); err != nil {
			return err
		}
		defer unlock()
		unlock, err = lockCache(a.data, a.cache(f.cache))
		if err != nil {
			return err
		}
		defer unlock()
	}
	cat, err := gugik.OpenCatalog(a.data)
	if err != nil {
		return err
	}
	cl := gugik.NewClient()
	cl.Index = filepath.Join(a.cache(f.cache), indexDir)
	force, err := edit(ctx, cat, cl)
	if err != nil {
		return err
	}
	jobs := cat.Jobs(force)
	in := &gugik.Installer{Client: cl, Catalog: cat, Cache: a.cache(f.cache), Jobs: f.jobs, KeepRaw: f.keepRaw, Force: force}
	need, err := in.Needs(jobs)
	if err != nil {
		return err
	}
	p := summarize(jobs)
	p.Files, p.Bytes, p.Disk = need.Files, need.Bytes, need.Disk
	if a.json {
		if err := writeJSON(os.Stdout, p); err != nil {
			return err
		}
	} else {
		a.showPlan(p, in.Cache)
	}
	if f.dry {
		return nil
	}
	if len(jobs) > 0 && !a.yes {
		ok, err := confirm(ctx, "Continue?")
		if err != nil || !ok {
			return errors.Join(err, errors.New("stopped; nothing was changed"))
		}
	}
	if err := errors.Join(a.writeSideFiles(), cat.Save()); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(a.data, ridgeline.ClimateFile)); errors.Is(err, os.ErrNotExist) && !f.noClim && len(cat.Areas) > 0 {
		// The terrain is usable without the climate, so this is not a reason to stop.
		if err := a.getClimate(ctx, nil); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			fmt.Fprintln(os.Stderr, "No climate data:", err)
		}
	}
	if len(jobs) == 0 {
		return nil
	}
	start := time.Now()
	if err := a.run(ctx, in, jobs, p); err != nil {
		if errors.Is(err, context.Canceled) {
			fmt.Fprintln(os.Stderr, "Stopped. Continue with: clearhop doctor update --resume")
			return context.Canceled
		}
		if errors.Is(err, gugik.ErrMissing) {
			err = fmt.Errorf("%w\nthe sheet index can be old; read it again with \"clearhop doctor update AREA\"", err)
		}
		if errors.Is(err, ridgeline.ErrCorrupt) {
			err = fmt.Errorf("%w\nfind the damaged data with \"clearhop doctor verify\"", err)
		}
		return err
	}
	if !a.json {
		total := 0
		for _, t := range cat.Tiles {
			total += t.Bytes
		}
		a.ui.bar(segment{"done", cGreen}, segment{plural(len(jobs), "tile") + " changed", cWater}, segment{fmt.Sprintf("%s on disk", size(int64(total))), cDim}, segment{time.Since(start).Round(time.Second).String(), cDim})
	}
	return nil
}

// plan is the work of a command, in numbers.
type plan struct {
	Build   int            `json:"tiles_to_build"`
	Extend  int            `json:"tiles_to_change"`
	Cover   int            `json:"tiles_with_new_land_cover"`
	Delete  int            `json:"tiles_to_delete"`
	Sheets  int            `json:"sheets"`
	Files   int            `json:"downloads"`
	Bytes   int64          `json:"download_bytes_estimate"`
	Disk    int64          `json:"disk_bytes_estimate"` // at the largest moment
	Surveys map[string]int `json:"sheets_by_survey"`
}

func summarize(jobs []gugik.TileJob) (p plan) {
	p.Surveys = map[string]int{}
	seen := map[string]bool{}
	for _, j := range jobs {
		switch {
		case j.Delete:
			p.Delete++
		case j.Recover:
			p.Cover++
		case j.Fresh:
			p.Build++
		default:
			p.Extend++
		}
		for _, s := range j.Need {
			if k := s.Key(); !seen[k] {
				seen[k] = true
				p.Sheets++
				src := s.Source()
				p.Surveys[fmt.Sprintf("%d %s ±%.0f cm", s.Year, src.Kind, src.Sigma())]++
			}
		}
	}
	return
}

func (a *app) showPlan(p plan, cache string) {
	if p.Build+p.Extend+p.Cover+p.Delete == 0 {
		a.ui.bar(segment{"doctor", cWater}, segment{"nothing to do, the data is complete", cGreen})
		return
	}
	a.ui.bar(segment{"plan", cWater}, segment{plural(p.Build+p.Extend+p.Cover, "tile") + " to build", cGreen}, segment{size(p.Bytes) + " to download", cYellow})
	rows := [][]string{}
	add := func(n int, what string) {
		if n > 0 {
			rows = append(rows, []string{what, fmt.Sprint(n)})
		}
	}
	add(p.Build, "New tiles")
	add(p.Extend, "Tiles that change")
	add(p.Cover, "Tiles with new land cover")
	add(p.Delete, "Tiles to delete")
	add(p.Files, "Files to download")
	for _, k := range sortedKeys(p.Surveys) {
		add(p.Surveys[k], "Sheets: "+k)
	}
	if p.Bytes > 0 {
		rows = append(rows, []string{fmt.Sprintf("Time at %.1f MB/s", rate/1e6), (time.Duration(float64(p.Bytes)/rate) * time.Second).Round(time.Minute).String()})
	}
	if p.Disk > 0 {
		rows = append(rows, []string{"Free space for the work", size(p.Disk)})
	}
	a.ui.table([]string{"Work", "Amount"}, rows, 1)
	if f := gugik.FreeBytes(cache); f >= 0 && f < p.Disk+1e9 {
		a.ui.println(a.ui.mark(attention) + " only " + size(f) + " of free space")
	}
}

// lockCache reserves the directory for downloads, because two data directories can use the same one.
func lockCache(data, cache string) (unlock func(), err error) {
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return nil, err
	}
	a, e1 := os.Stat(data)
	b, e2 := os.Stat(cache)
	if err := errors.Join(e1, e2); err != nil {
		return nil, err
	}
	if os.SameFile(a, b) { // LockFetch is sufficient
		return func() {}, nil
	}
	if unlock, err = gugik.Lock(cache); err != nil {
		return nil, fmt.Errorf("cache %s: %w", cache, err)
	}
	return unlock, nil
}

// confirm asks a question. It stops waiting for the answer when the context ends.
func confirm(ctx context.Context, q string) (bool, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false, errors.New("this is not an interactive terminal; add --yes")
	}
	fmt.Fprintf(os.Stderr, "%s [y/N] ", q)
	return answer(ctx, os.Stdin)
}

func answer(ctx context.Context, in io.Reader) (bool, error) {
	r, err := cancelreader.NewReader(in)
	if err != nil {
		return false, err
	}
	defer r.Close()
	type line struct {
		s   string
		err error
	}
	ch := make(chan line, 1)
	go func() {
		s, err := bufio.NewReader(r).ReadString('\n')
		ch <- line{s, err}
	}()
	select {
	case <-ctx.Done():
		if r.Cancel() { // the output of the error asks the terminal for its colours, and this read must not take the answer
			<-ch
		}
		fmt.Fprintln(os.Stderr)
		return false, ctx.Err()
	case l := <-ch:
		s := strings.ToLower(strings.TrimSpace(l.s))
		return l.err == nil && (s == "y" || s == "yes"), l.err
	}
}
