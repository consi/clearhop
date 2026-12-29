// Package itu makes the climate file of a ridgeline store from the digital maps of the ITU-R recommendations.
//
// The maps are not part of this program, because the ITU does not permit their redistribution. Each user gets them from the ITU.
package itu

import (
	"archive/zip"
	"bufio"
	"bytes"
	"cmp"
	"compress/flate"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/consi/clearhop/ridgeline"
)

// Archive is a file with maps on the server of the ITU.
type Archive struct{ Name, URL string }

// Archives returns the files that Build needs.
func Archives() []Archive {
	const base = "https://www.itu.int/dms_pubrec/itu-r/rec/p/"
	return []Archive{
		{"P.2001-6", base + "R-REC-P.2001-6-202509-I!!ZIP-E.zip"},
		{"P.453-14", base + "R-REC-P.453-14-201908-I!!ZIP-E.zip"},
		{"P.837-8", base + "R-REC-P.837-8-202509-I!!ZIP-E.zip"},
	}
}

// The grid of the climate file covers only Poland and a margin of 15 km or more. All map grids have nodes on multiples of 0.125 degrees, so
// the interpolation in the climate file gives the same values as the interpolation in the maps.
const (
	north, west  = 55.125, 13.75
	step         = .125
	width, depth = 87, 52
)

// layout is the position of the values in a map, in degrees.
type layout struct {
	north, west, step float64
	rows, cols        int
}

var (
	fine   = layout{90, 0, .75, 241, 481}
	coarse = layout{90, 0, 1.5, 121, 241}
	rain   = layout{90, 0, 1.125, 161, 321}
	zones  = layout{89.75, -179.75, .5, 360, 720}
)

const latFile, lonFile = "lat_r001.txt", "lon_r001.txt"

var maps = []struct {
	file, field, unit, origin string
	scale                     int
	sign                      float64
	at                        *layout // nil = the files latFile and lonFile have the positions
	nearest                   bool
}{
	{"r001.txt", ridgeline.Rain001, "mm/h", "ITU-R P.837-8", 100, 1, nil, false},
	{"dn65m_01d00_v1.txt", ridgeline.DN65, "N/km", "ITU-R P.453-14", 100, 1, &fine, false},
	{"dndz_01.txt", "dndz", "N/km", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"dn_median.txt", ridgeline.DN50, "N/km", "ITU-R P.2001-6", 100, -1, &coarse, false}, // the map has positive values
	{"dn_supslope.txt", "dnsup", "N/km", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"dn_subslope.txt", "dnsub", "N/km", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"esarain_pr6_v5.txt", "rain6h", "%", "ITU-R P.2001-6", 100, 1, &rain, false},
	{"esarain_mt_v5.txt", "rainyear", "mm", "ITU-R P.2001-6", 10, 1, &rain, false},
	{"esarain_beta_v5.txt", "rainconv", "", "ITU-R P.2001-6", 1000, 1, &rain, false},
	{"h0.txt", "isotherm", "km", "ITU-R P.2001-6", 1000, 1, &coarse, false},
	{"surfwv_50_fixed.txt", "vapour", "g/m3", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"foes0.1.txt", "foes01", "MHz", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"foes01.txt", "foes1", "MHz", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"foes10.txt", "foes10", "MHz", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"foes50.txt", "foes50", "MHz", "ITU-R P.2001-6", 100, 1, &coarse, false},
	{"tropoclim.txt", "tropo", "zone", "ITU-R P.2001-6", 1, 1, &zones, true},
}

// Source is an open zip file. It can be on a web server: Build reads only the parts of the file that it needs.
type Source struct {
	io.ReaderAt
	Name string
	Size int64
}

// Build reads the maps from zip files and cuts out Poland. A zip file can contain other zip files.
func Build(files ...Source) (*ridgeline.Climate, error) {
	want := map[string][]byte{latFile: nil, lonFile: nil}
	for _, m := range maps {
		want[m.file] = nil
	}
	files = slices.Clone(files) // the small files first, because the large file also has programs that are not necessary
	slices.SortFunc(files, func(a, b Source) int { return cmp.Compare(a.Size, b.Size) })
	for _, f := range files {
		if err := collect(f, f.Size, want, 0); err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	for name, b := range want {
		if b == nil {
			return nil, fmt.Errorf("the archives do not contain the map %s", name)
		}
	}
	c := &ridgeline.Climate{North: north, West: west, Step: step, W: width, H: depth}
	for _, m := range maps {
		l := m.at
		if l == nil {
			var err error
			if l, err = positions(want[latFile], want[lonFile]); err != nil {
				return nil, err
			}
		}
		v, err := cut(want[m.file], *l, m.nearest)
		if err != nil {
			return nil, fmt.Errorf("map %s: %w", m.file, err)
		}
		for i := range v {
			v[i] *= m.sign
		}
		c.Fields = append(c.Fields, ridgeline.Field{Name: m.field, Unit: m.unit, Origin: m.origin, Scale: m.scale, Values: v})
	}
	return c, nil
}

const maxFile = 512 << 20

// collect puts the content of the files in want. It opens the zip files in the archive from small to large, and it stops when it
// has all files. It skips the maps of the wet term of refractivity and the programs of P.837, because they are very large.
func collect(r io.ReaderAt, size int64, want map[string][]byte, level int) error {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return err
	}
	base := func(f *zip.File) string { return strings.ToLower(path.Base(strings.ReplaceAll(f.Name, "\\", "/"))) }
	var inner []*zip.File
	for _, f := range z.File {
		name := base(f)
		if old, ok := want[name]; ok && old == nil {
			if want[name], err = read(f); err != nil {
				return err
			}
		} else if strings.HasSuffix(name, ".zip") && level < 3 && !strings.Contains(name, "nwet") && !strings.Contains(name, "convrrstat") {
			inner = append(inner, f)
		}
	}
	slices.SortStableFunc(inner, func(a, b *zip.File) int { return cmp.Compare(a.UncompressedSize64, b.UncompressedSize64) })
	for _, f := range inner {
		missing := false
		for _, b := range want {
			missing = missing || b == nil
		}
		if !missing {
			return nil
		}
		if f.Method == zip.Store { // no need to read the complete file
			at, err := f.DataOffset()
			if err != nil {
				return err
			}
			if err := collect(io.NewSectionReader(r, at, int64(f.CompressedSize64)), int64(f.CompressedSize64), want, level+1); err != nil {
				return fmt.Errorf("%s: %w", f.Name, err)
			}
			continue
		}
		b, err := read(f)
		if err != nil {
			return err
		}
		if err := collect(bytes.NewReader(b), int64(len(b)), want, level+1); err != nil {
			return fmt.Errorf("%s: %w", f.Name, err)
		}
	}
	return nil
}

// read decompresses a file. It reads large parts of the archive at a time, so a web server gets few requests.
func read(f *zip.File) ([]byte, error) {
	if f.UncompressedSize64 > maxFile {
		return nil, fmt.Errorf("%s is too large", f.Name)
	}
	raw, err := f.OpenRaw()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	var r io.Reader = bufio.NewReaderSize(raw, int(min(f.CompressedSize64+1, 8<<20)))
	switch f.Method {
	case zip.Store:
	case zip.Deflate:
		r = flate.NewReader(r)
	default:
		return nil, fmt.Errorf("%s has compression method %d", f.Name, f.Method)
	}
	b, err := io.ReadAll(io.LimitReader(r, maxFile))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", f.Name, err)
	}
	if uint64(len(b)) != f.UncompressedSize64 || crc32.ChecksumIEEE(b) != f.CRC32 {
		return nil, fmt.Errorf("%s: checksum", f.Name)
	}
	return b, nil
}

// rows calls f for each line that has values.
func rows(b []byte, f func(row int, fields [][]byte) error) (n int, err error) {
	for line := range bytes.Lines(b) {
		if v := bytes.Fields(line); len(v) > 0 {
			if err := f(n, v); err != nil {
				return n, err
			}
			n++
		}
	}
	return n, nil
}
func number(b []byte) (float64, error) {
	v, err := strconv.ParseFloat(string(b), 64)
	if err == nil && (math.IsNaN(v) || math.IsInf(v, 0)) {
		err = errors.New("not a number")
	}
	return v, err
}

// positions gets the layout of a map from the maps of its latitudes and longitudes.
func positions(lat, lon []byte) (*layout, error) {
	l := &layout{}
	var first, last [2]float64
	for i, b := range [][]byte{lat, lon} {
		n, err := rows(b, func(row int, f [][]byte) (err error) {
			if row == 0 {
				l.cols = len(f)
				first[i], err = number(f[0])
			}
			if err == nil {
				last[i], err = number(f[len(f)-1])
			}
			return
		})
		if err != nil {
			return nil, err
		}
		l.rows = n
	}
	if l.rows < 2 || l.cols < 2 {
		return nil, errors.New("the position maps are empty")
	}
	l.north, l.west = first[0], first[1]
	l.step = (last[1] - first[1]) / float64(l.cols-1)
	if s := (last[0] - first[0]) / float64(l.rows-1); !(l.step > 0) || math.Abs(math.Abs(s)-l.step) > 1e-6 {
		return nil, fmt.Errorf("the position maps have steps of %g and %g degrees", s, l.step)
	} else if s > 0 {
		l.step = -l.step // the first row is the south row
	}
	return l, nil
}

// cut interpolates a map on the grid of the climate file. A negative step means that the rows go from south to north.
func cut(b []byte, l layout, nearest bool) ([]float64, error) {
	dx, dy := math.Abs(l.step), l.step
	y0, y1 := (l.north-north)/dy, (l.north-(north-step*(depth-1)))/dy
	lo, hi := int(math.Floor(math.Min(y0, y1))), int(math.Ceil(math.Max(y0, y1)))
	keep := map[int][]float64{}
	n, err := rows(b, func(row int, f [][]byte) error {
		if len(f) != l.cols {
			return fmt.Errorf("row %d has %d values, not %d", row+1, len(f), l.cols)
		}
		if row < lo || row > hi {
			return nil
		}
		v := make([]float64, len(f))
		for i := range f {
			var err error
			if v[i], err = number(f[i]); err != nil {
				return fmt.Errorf("row %d: %w", row+1, err)
			}
		}
		keep[row] = v
		return nil
	})
	if err != nil {
		return nil, err
	}
	if n != l.rows {
		return nil, fmt.Errorf("%d rows, not %d", n, l.rows)
	}
	o := make([]float64, 0, width*depth)
	for j := range depth {
		for i := range width {
			x, y := (west+step*float64(i)-l.west)/dx, (l.north-(north-step*float64(j)))/dy
			if nearest {
				o = append(o, keep[int(math.Floor(y+.5))][int(math.Floor(x+.5))])
				continue
			}
			i0, j0 := int(math.Floor(x)), int(math.Floor(y))
			x -= float64(i0)
			y -= float64(j0)
			a, c := keep[j0], keep[j0]
			if y > 0 {
				c = keep[j0+1]
			}
			i1 := min(i0+1, l.cols-1)
			o = append(o, (a[i0]*(1-x)+a[i1]*x)*(1-y)+(c[i0]*(1-x)+c[i1]*x)*y)
		}
	}
	return o, nil
}
