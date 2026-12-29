package main

import (
	"errors"
	"fmt"
	"image/color"
	"math"
	"os"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/spf13/cobra"

	"github.com/consi/clearhop/ridgeline"
)

func (a *app) inspect() *cobra.Command {
	return &cobra.Command{
		Use:   "inspect [AREA|TILE|FILE...]",
		Short: "Show what is in the data on disk",
		Long:  "Inspect shows a list of the installed tiles. For one tile (31/30) or one file, it shows the sections, the surveys with\ntheir errors, the precision and a small map.",
		Example: `clearhop doctor inspect
clearhop doctor inspect county:1404
clearhop doctor inspect 32/30
clearhop doctor inspect borders.lpb`,
		RunE: func(c *cobra.Command, args []string) error {
			if len(args) == 1 {
				if p, ok := a.file(args[0]); ok && filepath.Ext(p) == ridgeline.ExportExt {
					src, err := openSource(c.Context(), p, false)
					if err != nil {
						return err
					}
					defer src.Close()
					x, err := ridgeline.OpenExport(src, src.size)
					if err != nil {
						return err
					}
					return a.showExport(x, nil, true)
				} else if ok {
					return a.inspectFile(c, p)
				}
			}
			ids, err := a.installed(args)
			if err != nil {
				return err
			}
			var all []tileSummary
			for _, id := range ids {
				i, err := ridgeline.VerifyFile(c.Context(), id.Path(a.data), false)
				if err != nil {
					return fmt.Errorf("tile %v: %w", id, err)
				}
				all = append(all, tileSummary{Tile: id.String(), Bytes: i.Bytes, Covered: i.Covered, MeanSigma: i.MeanSigma, Surveys: surveys(&i)})
			}
			if a.json {
				return writeJSON(os.Stdout, all)
			}
			var rows [][]string
			var total int64
			land := 0.
			for _, t := range all {
				total += int64(t.Bytes)
				land += t.Covered * 16.384 * 16.384
				rows = append(rows, []string{t.Tile, a.ui.meter(t.Covered, 10, cGreen) + fmt.Sprintf(" %3.0f %%", 100*t.Covered), size(int64(t.Bytes)), fmt.Sprintf("%.0f cm", t.MeanSigma), strings.Join(t.Surveys, ", ")})
			}
			a.ui.bar(segment{"inspect", cWater}, segment{plural(len(all), "tile"), cGreen}, segment{fmt.Sprintf("%.0f km²", land), cYellow}, segment{size(total), cDim})
			a.ui.table([]string{"Tile E/N", "Data", "Size", "Error 1σ", "Surveys"}, rows, 2, 3)
			return nil
		},
	}
}

type tileSummary struct {
	Tile      string   `json:"tile"`
	Bytes     int      `json:"bytes"`
	Covered   float64  `json:"covered"`
	MeanSigma float64  `json:"mean_sigma_cm"`
	Surveys   []string `json:"surveys"`
}

func surveys(i *ridgeline.TileInfo) (o []string) {
	seen := map[string]bool{}
	for k, s := range i.Sources {
		n := fmt.Sprintf("%d %s", s.Year, s.Kind)
		if s.Kind != ridgeline.NoData && i.Cells[k] > 0 && !seen[n] {
			seen[n] = true
			o = append(o, n)
		}
	}
	return
}

// file changes an argument into a path, if it is a tile number, a file in the data directory or another file.
func (a *app) file(s string) (string, bool) {
	var id ridgeline.TileID
	if n, _ := fmt.Sscanf(s, "%d/%d", &id.E, &id.N); n == 2 && id.String() == s {
		return id.Path(a.data), true
	}
	if !strings.HasSuffix(s, ".lpb") && !strings.HasSuffix(s, ridgeline.ExportExt) {
		return "", false
	}
	if _, err := os.Stat(s); err != nil {
		if p := filepath.Join(a.data, s); !filepath.IsAbs(s) {
			return p, true
		}
	}
	return s, true
}

func (a *app) inspectFile(c *cobra.Command, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	i, err := ridgeline.VerifyBytes(c.Context(), b, false)
	if errors.Is(err, ridgeline.ErrVersion) { // perhaps not a tile
		if m, e := ridgeline.ParseBorders(b); e == nil {
			if a.json {
				return writeJSON(os.Stdout, map[string]any{"type": "boundaries", "bytes": len(b), "units": len(m.Units()), "names": len(m.Names())})
			}
			a.ui.bar(segment{"boundaries", cWater}, segment{size(int64(len(b))), cDim})
			a.ui.table([]string{"Content", "Amount"}, [][]string{{"Cadastral units", fmt.Sprint(len(m.Units()))}, {"Names of voivodeships and counties", fmt.Sprint(len(m.Names()))}}, 1)
			return nil
		}
		if m, e := ridgeline.ParseClimate(b); e == nil {
			if a.json {
				return writeJSON(os.Stdout, m)
			}
			a.ui.bar(segment{"climate", cWater}, segment{fmt.Sprintf("%d x %d values, %g° apart", m.W, m.H, m.Step), cGreen}, segment{size(int64(len(b))), cDim})
			var rows [][]string
			for _, f := range m.Fields {
				lo, hi := math.Inf(1), math.Inf(-1)
				for _, v := range f.Values {
					lo, hi = min(lo, v), max(hi, v)
				}
				rows = append(rows, []string{f.Name, fmt.Sprintf("%.1f to %.1f %s", lo, hi, f.Unit), f.Origin})
			}
			a.ui.table([]string{"Field", "Range", "Origin"}, rows)
			return nil
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if a.json {
		return writeJSON(os.Stdout, i)
	}
	u := a.ui
	centre := ridgeline.Point{E: i.Origin.E + float64(i.W*32), N: i.Origin.N - float64(i.H*32)}
	lat, lon := centre.LatLon()
	u.bar(segment{filepath.Base(filepath.Dir(path)) + "/" + strings.TrimSuffix(filepath.Base(path), ".lpb"), cWater}, segment{percent(i.Covered) + " data", cGreen}, segment{size(int64(i.Bytes)), cYellow}, segment{fmt.Sprintf("LPB1 v%s  centre %.4f, %.4f", i.Version, lat, lon), cDim})
	var rows [][]string
	names := map[string]string{"PROF": "precision profiles", "TABS": "coder tables", "SRCE": "surveys and errors", "INDX": "maximum pyramid", "NODE": "terrain overview", "BLKS": "terrain and obstacles", ridgeline.LandCover: "land cover", ridgeline.TreeDensity: "tree density"}
	for _, s := range i.Sections {
		v := float64(s.Bytes) / float64(i.Bytes)
		rows = append(rows, []string{s.Tag, names[s.Tag], u.meter(v, 16, cWater), size(int64(s.Bytes)), percent(v), fmt.Sprintf("%08x", s.CRC)})
	}
	u.table([]string{"Section", "Content", "", "Size", "Part", "CRC-32"}, rows, 3, 4)
	rows = nil
	all := 0
	for _, n := range i.Cells {
		all += n
	}
	for k, s := range i.Sources {
		if i.Cells[k] == 0 {
			continue
		}
		t, o := "", ""
		if s.Kind != ridgeline.NoData {
			t = fmt.Sprintf("%.0f cm", s.Sigma())
			o = fmt.Sprintf("%d cm", s.StepCM)
		}
		y := ""
		if s.Year > 0 {
			y = fmt.Sprint(s.Year)
		}
		rows = append(rows, []string{lipgloss.NewStyle().Foreground(tint(k)).Render(u.full), s.Kind.String(), y, o, t, percent(float64(i.Cells[k]) / float64(all)), s.ID})
	}
	u.table([]string{"", "Survey", "Year", "Grid", "Error 1σ", "Part", "Number"}, rows, 3, 4, 5)
	rows = nil
	blocks := i.W * i.H
	for k, p := range i.Precision {
		if i.PrecisionN[k] > 0 {
			rows = append(rows, []string{fmt.Sprintf("terrain ±%d cm", p.Terrain), percent(float64(i.PrecisionN[k]) / float64(blocks))})
		}
	}
	for k, n := range i.ObstacleN {
		if n > 0 {
			rows = append(rows, []string{[...]string{"no obstacles", "obstacles on 2 m", "obstacles on 4 m", "obstacles on 16 m"}[k], percent(float64(n) / float64(blocks))})
		}
	}
	u.table([]string{"Blocks", "Part"}, rows, 1)
	if i.W == 256 && i.H == 256 {
		u.sourceMap(&i)
	}
	return nil
}

func tint(k int) color.Color {
	return []color.Color{cDim, cGreen, cYellow, cWater, cRed, lipgloss.Color("#8E6BBF"), lipgloss.Color("#5FB8B0")}[k%7]
}

// sourceMap shows the main survey of each 4 x 4 blocks. One character has two map rows.
func (u *ui) sourceMap(i *ridgeline.TileInfo) {
	const step = 4
	at := func(x, y int) uint8 { return i.BlockSource[y*step*i.W+x*step] }
	for y := 0; y < i.H/step; y += 2 {
		var o strings.Builder
		for x := range i.W / step {
			if u.ascii || u.w.Profile <= colorprofile.ASCII { // without colours, the symbols would all look the same
				o.WriteByte(".123456789abcdefghijklmnopqrstuvwxyz"[min(int(at(x, y)), 35)])
				continue
			}
			o.WriteString(lipgloss.NewStyle().Foreground(tint(int(at(x, y)))).Background(tint(int(at(x, y+1)))).Render(u.half))
		}
		u.println(o.String())
	}
}
