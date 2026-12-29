package main

import (
	"errors"
	"fmt"
	"image/color"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/consi/clearhop/area"
	"github.com/consi/clearhop/gugik"
	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

func (a *app) doctor() *cobra.Command {
	c := &cobra.Command{
		Use:   "doctor",
		Short: "Examine, get and repair the map data",
		Long:  "Without a subcommand, doctor examines the data directory and tells you what to do.",
		Args:  cobra.NoArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return a.status() },
	}
	c.AddCommand(a.fetch(), a.climate(), a.update(), a.remove(), a.verify(), a.importData(), a.exportData(), a.inspect(), a.areas())
	return c
}

func (a *app) status() error {
	var l []check
	add := func(v level, name, result, hint string) {
		l = append(l, check{name, result, v, [...]string{"ok", "attention", "failed"}[v], hint})
	}
	cat, err := gugik.OpenCatalog(a.data)
	if err != nil {
		return err
	}
	total := int64(0)
	for _, t := range cat.Tiles {
		total += int64(t.Bytes)
	}
	if len(cat.Areas) == 0 {
		add(attention, "Areas", "no areas", "clearhop doctor fetch AREA")
	} else {
		var n []string
		for _, x := range cat.Areas {
			n = append(n, x.Name)
		}
		add(good, "Areas", strings.Join(n, ", "), "")
	}
	add(good, "Tiles", fmt.Sprintf("%s, %s", plural(len(cat.Tiles), "tile"), size(total)), "")
	if len(cat.Tiles) > 0 {
		p, err := cat.CheckFiles(false, nil)
		if err != nil {
			add(failed, "Files", err.Error(), "")
		} else if len(p) > 0 {
			add(failed, "Files", fmt.Sprintf("%s, first: tile %s: %v", plural(len(p), "problem"), p[0].Tile, p[0].Err), "clearhop doctor verify")
		} else {
			add(good, "Files", "all files are present and have the correct size", "")
		}
	}
	open := false
	for _, x := range cat.Areas {
		if i := x.Import; i != nil && len(i.Tiles) < i.Total {
			open = true
			add(attention, "Work", fmt.Sprintf("the import of %s has %d of %d tiles", x.Name, len(i.Tiles), i.Total), "clearhop doctor import "+i.File+" "+x.Key)
		}
	}
	if jobs := cat.Jobs(nil); len(jobs) > 0 {
		add(attention, "Work", plural(len(jobs), "tile")+" not complete", "clearhop doctor update --resume")
	} else if len(cat.Tiles) > 0 && !open {
		add(good, "Work", "complete", "")
	}
	for name, parse := range map[string]func([]byte) error{
		ridgeline.BordersFile: func(b []byte) error { _, err := ridgeline.ParseBorders(b); return err },
		ridgeline.ClimateFile: func(b []byte) error { _, err := ridgeline.ParseClimate(b); return err },
	} {
		title := map[string]string{ridgeline.BordersFile: "Boundaries", ridgeline.ClimateFile: "Climate"}[name]
		b, err := os.ReadFile(filepath.Join(a.data, name))
		switch {
		case errors.Is(err, os.ErrNotExist):
			if name == ridgeline.ClimateFile {
				add(attention, title, "not installed; the budgets need it", "clearhop doctor climate")
			} else {
				add(good, title, "from the program", "")
			}
		case err != nil:
			add(failed, title, err.Error(), "")
		default:
			if err := parse(b); err != nil {
				add(failed, title, err.Error(), map[string]string{ridgeline.BordersFile: "clearhop doctor fetch AREA writes a new file", ridgeline.ClimateFile: "clearhop doctor climate"}[name])
			} else {
				add(good, title, size(int64(len(b))), "")
			}
		}
	}
	if n, b := usage(a.cache("")); n > 0 {
		add(attention, "Downloads", fmt.Sprintf("%s, %s", plural(n, "file"), size(b)), "they are not necessary after a complete installation: "+a.cache(""))
	}
	if f := gugik.FreeBytes(a.data); f >= 0 {
		v, hint := good, ""
		if f < 5e9 {
			v, hint = attention, "an installation needs approximately 5 GB for work files"
		}
		add(v, "Free space", size(f), hint)
	}
	// Map iteration has no fixed sequence.
	order := []string{"Areas", "Tiles", "Files", "Work", "Boundaries", "Climate", "Downloads", "Free space"}
	var s []check
	for _, n := range order {
		for _, c := range l {
			if c.Name == n {
				s = append(s, c)
			}
		}
	}
	worst := good
	for _, c := range s {
		worst = max(worst, c.Level)
	}
	bad := errors.New("the data has problems")
	if a.json {
		if err := writeJSON(os.Stdout, map[string]any{"data": a.data, "checks": s}); err != nil || worst < failed {
			return err
		}
		return bad
	}
	text := [...]string{"data is ready", "action recommended", "data has problems"}[worst]
	a.ui.bar(segment{"clearhop doctor", cWater}, segment{text, []color.Color{cGreen, cYellow, cRed}[worst]}, segment{a.data, cDim})
	if a.ui.checks(s); worst == failed {
		return bad
	}
	return nil
}

func (a *app) cache(flag string) string {
	if flag != "" {
		return flag
	}
	return filepath.Join(a.data, "cache")
}

// indexDir is the part of the cache with the answers of the sheet index. They are small, and fetch deletes the old ones.
const indexDir = "index"

func usage(dir string) (files int, bytes int64) {
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && p == filepath.Join(dir, indexDir) {
			return filepath.SkipDir
		}
		if err == nil && !d.IsDir() && d.Name() != ".lock" {
			if i, err := d.Info(); err == nil {
				files++
				bytes += i.Size()
			}
		}
		return nil
	})
	return
}

func (a *app) areas() *cobra.Command {
	return &cobra.Command{
		Use:     "areas [NAME|CODE]",
		Aliases: []string{"search"},
		Short:   "Find the name of an area",
		Long:    "Areas finds voivodeships, counties and municipalities by name or TERYT code. Polish letters are not necessary.\nWithout an argument, it shows the voivodeships.\n\nAll commands accept these forms of AREA:\n\n" + area.AreaHelp,
		Args:    cobra.ArbitraryArgs,
		RunE: func(_ *cobra.Command, args []string) error {
			m, err := area.Poland()
			if err != nil {
				return err
			}
			l := m.Search(strings.Join(args, " "))
			if len(args) == 0 {
				l = l[:16]
			}
			if len(l) == 0 {
				x, err := m.ParseArea(strings.Join(args, " ")) // a circle or a box, or a reason
				if err != nil {
					return err
				}
				l = []area.Match{{Key: x.Key, Kind: "area", Name: x.Name}}
			}
			if a.json {
				return writeJSON(os.Stdout, l)
			}
			var rows [][]string
			for _, x := range l[:min(len(l), 40)] {
				rows = append(rows, []string{x.Key, x.Name, x.Parent})
			}
			a.ui.table([]string{"Area", "Name", "Part of"}, rows)
			if len(l) > 40 {
				a.ui.println(dim(fmt.Sprintf("%d more; use a longer name", len(l)-40)))
			}
			return nil
		},
	}
}

func (a *app) verify() *cobra.Command {
	var deep bool
	c := &cobra.Command{
		Use:   "verify [AREA...]",
		Short: "Check the data on disk",
		Long:  "Verify compares all files with the catalog and examines their checksums. With --deep, it also decodes each block and\nmakes sure that no decoded surface is higher than the maximum pyramid.",
		RunE: func(c *cobra.Command, args []string) error {
			cat, err := gugik.OpenCatalog(a.data)
			if err != nil {
				return err
			}
			areas, err := parseAreas(args)
			if err != nil {
				return err
			}
			var in func(ridgeline.TileID) bool
			if len(areas) > 0 {
				in = func(id ridgeline.TileID) bool { return touches(areas, id) }
			}
			ids, missing := a.installed(args)
			if missing != nil && !errors.Is(missing, errNoTiles) {
				return missing
			}
			p, err := cat.CheckFiles(true, in)
			if err != nil {
				return err
			}
			if len(p) == 0 && missing != nil { // not in the catalog and not on the disk
				return missing
			}
			bad := map[string]string{}
			for _, x := range p {
				bad[x.Tile] = x.Err.Error()
			}
			for i, id := range ids {
				if a.ui.tty && !a.json {
					fmt.Fprintf(os.Stderr, "\r%d/%d ", i+1, len(ids))
				}
				if _, err := ridgeline.VerifyFile(c.Context(), id.Path(a.data), deep); err != nil {
					if c.Context().Err() != nil {
						return c.Context().Err()
					}
					bad[id.String()] = err.Error()
				}
			}
			if a.ui.tty && !a.json {
				fmt.Fprint(os.Stderr, "\r\033[K")
			}
			if a.json {
				if err := writeJSON(os.Stdout, map[string]any{"tiles": len(ids), "deep": deep, "problems": bad}); err != nil {
					return err
				}
			} else if len(bad) == 0 {
				a.ui.bar(segment{"verify", cWater}, segment{plural(len(ids), "tile") + " correct", cGreen})
			} else {
				a.ui.bar(segment{"verify", cWater}, segment{plural(len(bad), "problem"), cRed})
				var rows [][]string
				for k, v := range bad {
					rows = append(rows, []string{k, v})
				}
				a.ui.table([]string{"Tile", "Problem"}, rows)
				for _, s := range repairs(cat, bad) {
					a.ui.println(dim("Repair with: " + s))
				}
			}
			if len(bad) > 0 {
				return errors.New("the data has problems")
			}
			return nil
		},
	}
	c.Flags().BoolVar(&deep, "deep", false, "also decode all blocks")
	return c
}

// repairs returns the commands that replace damaged tiles.
func repairs(cat *gugik.Catalog, bad map[string]string) (o []string) {
	for _, x := range cat.Areas {
		for id := range cat.TilesOf(x.Key) {
			if _, ok := bad[id.String()]; !ok {
				continue
			}
			s := "clearhop doctor fetch " + x.Key + " --force"
			if x.Import != nil {
				s = "clearhop doctor import " + x.Import.File + " " + x.Key
			}
			o = append(o, s)
			break
		}
	}
	if o == nil {
		o = []string{"clearhop doctor fetch AREA --force"}
	}
	return
}

var errNoTiles = errors.New("there is no data for this area")

func touches(areas []*area.Area, id ridgeline.TileID) bool {
	return slices.ContainsFunc(areas, func(x *area.Area) bool { return x.Touches(id.Bounds()) })
}

// installed returns the installed tiles that touch the areas, or all installed tiles.
func (a *app) installed(args []string) ([]ridgeline.TileID, error) {
	st, err := a.store()
	if err != nil {
		return nil, err
	}
	defer st.Close()
	l, err := st.List()
	if err != nil || len(args) == 0 {
		return l, err
	}
	areas, err := parseAreas(args)
	if err != nil {
		return nil, err
	}
	var o []ridgeline.TileID
	for _, id := range l {
		if touches(areas, id) {
			o = append(o, id)
		}
	}
	if len(o) == 0 {
		return nil, errNoTiles
	}
	return o, nil
}

func parseAreas(args []string) (o []*area.Area, err error) {
	m, err := area.Poland()
	if err != nil {
		return nil, err
	}
	return m.ParseAreas(args)
}

// writeSideFiles puts the boundaries next to the tiles.
func (a *app) writeSideFiles() error {
	for name, b := range poland.Files() {
		p := filepath.Join(a.data, name)
		if old, err := os.ReadFile(p); err == nil && string(old) == string(b) {
			continue
		}
		if err := ridgeline.WriteFileAtomic(p, b); err != nil {
			return err
		}
	}
	return nil
}
