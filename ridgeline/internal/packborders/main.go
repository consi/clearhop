// Command packborders makes the boundary file from the cadastral units of the state register of boundaries (PRG, GUGiK).
//
//	packborders A05.shp borders.lpb
//
// The shapefile A05_Granice_jednostek_ewidencyjnych.shp and its .dbf file are in the archive
// https://opendata.geoportal.gov.pl/prg/granice/00_jednostki_administracyjne.zip. The names of voivodeships and counties are in
// names.tsv, because they are not part of these units.
package main

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"log"
	"math"
	"os"
	"strings"

	"github.com/consi/clearhop/ridgeline"
)

//go:embed names.tsv
var namesFile string

func main() {
	log.SetFlags(0)
	if len(os.Args) != 3 {
		log.Fatal("usage: packborders A05.shp borders.lpb")
	}
	var names []ridgeline.Name
	for _, s := range strings.Split(strings.TrimSpace(namesFile), "\n") {
		code, name, _ := strings.Cut(s, "\t")
		names = append(names, ridgeline.Name{Code: code, Name: name})
	}
	units, err := readUnits(strings.TrimSuffix(os.Args[1], ".shp") + ".dbf")
	if err != nil {
		log.Fatal(err)
	}
	shapes, err := readShapes(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	b, err := ridgeline.EncodeBorders(units, names, shapes)
	if err == nil {
		_, err = ridgeline.ParseBorders(b)
	}
	if err == nil {
		err = ridgeline.WriteFileAtomic(os.Args[2], b)
	}
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%d units, %d bytes\n", len(units), len(b))
}

// kinds are the unit types that the register adds to a name: town, rural area, rural municipality and urban municipality. The
// last digit of the unit code has the same information.
var kinds = []string{" - miasto", " - obszar wiejski", " - gmina wiejska", " - gmina miejska"}

func readUnits(path string) (o []ridgeline.Unit, err error) {
	d, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	rows, start, size := int(le.Uint32(d[4:])), int(le.Uint16(d[8:])), int(le.Uint16(d[10:]))
	type field struct{ from, to int }
	fields := map[string]field{}
	at := 1
	for q := 32; d[q] != 13; q += 32 {
		n := int(d[q+16])
		fields[string(bytes.TrimRight(d[q:q+11], "\x00"))] = field{at, at + n}
		at += n
	}
	code, name := fields["JPT_KOD_JE"], fields["JPT_NAZWA_"]
	if code.to == 0 || name.to == 0 {
		return nil, fmt.Errorf("%s does not have the columns JPT_KOD_JE and JPT_NAZWA_", path)
	}
	for i := range rows {
		r := d[start+i*size:]
		n := strings.TrimSpace(string(r[name.from:name.to]))
		for _, s := range kinds {
			n = strings.TrimSuffix(n, s)
		}
		o = append(o, ridgeline.Unit{Code: strings.TrimSpace(string(r[code.from:code.to])), Name: n})
	}
	return o, nil
}

// readShapes reads the polygons and changes longitude and latitude to EPSG:2180.
func readShapes(path string) (o [][][]ridgeline.Point, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	f := func(b []byte) float64 { return math.Float64frombits(le.Uint64(b)) }
	for q := 100; q < len(b); {
		n := 2 * int(binary.BigEndian.Uint32(b[q+4:]))
		r := b[q+8 : q+8+n]
		q += 8 + n
		if le.Uint32(r)%10 != 5 {
			return nil, fmt.Errorf("%s has a shape that is not a polygon", path)
		}
		parts, points := int(le.Uint32(r[36:])), int(le.Uint32(r[40:]))
		var rings [][]ridgeline.Point
		for k := range parts {
			from, to := int(le.Uint32(r[44+4*k:])), points
			if k+1 < parts {
				to = int(le.Uint32(r[48+4*k:]))
			}
			ring := make([]ridgeline.Point, to-from)
			for i := range ring {
				c := r[44+4*parts+16*(from+i):]
				ring[i] = ridgeline.FromLatLon(f(c[8:]), f(c))
			}
			rings = append(rings, ring)
		}
		o = append(o, rings)
	}
	return o, nil
}
