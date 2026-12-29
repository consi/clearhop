package gugik

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
)

// demTile is a GeoTIFF with heights on a grid of latitude and longitude. An empty tile is sea.
type demTile struct {
	w, h        int
	north, west float64 // centre of the first pixel, degrees
	dx, dy      float64
	v           []float32
}

// at interpolates the height in m. At the edge it uses the nearest pixel.
func (d *demTile) at(lat, lon float64) float64 {
	if d.v == nil {
		return 0
	}
	x := math.Max(0, math.Min(float64(d.w-1), (lon-d.west)/d.dx))
	y := math.Max(0, math.Min(float64(d.h-1), (d.north-lat)/d.dy))
	i, j := int(x), int(y)
	i1, j1 := min(i+1, d.w-1), min(j+1, d.h-1)
	x -= float64(i)
	y -= float64(j)
	f := func(i, j int) float64 { return float64(d.v[j*d.w+i]) }
	return (f(i, j)*(1-x)+f(i1, j)*x)*(1-y) + (f(i, j1)*(1-x)+f(i1, j1)*x)*y
}

const maxPixels = 1 << 26

// parseTIFF reads the first image of a TIFF file with one 32-bit float channel, in tiles or strips, without compression or
// with deflate. This is what Copernicus DEM uses.
func parseTIFF(b []byte) (d *demTile, err error) {
	defer func() {
		if recover() != nil {
			d, err = nil, errors.New("damaged TIFF file")
		}
	}()
	b = b[:len(b):len(b)] // a slice expression after the end must fail
	var bo binary.ByteOrder = binary.LittleEndian
	switch string(b[:4]) {
	case "II*\x00":
	case "MM\x00*":
		bo = binary.BigEndian
	default:
		return nil, errors.New("not a TIFF file")
	}
	dir := b[bo.Uint32(b[4:]):]
	tag := map[uint16][]float64{}
	for i := range int(bo.Uint16(dir)) {
		e := dir[2+12*i:]
		id, kind, n := bo.Uint16(e), bo.Uint16(e[2:]), int(bo.Uint32(e[4:]))
		size := map[uint16]int{1: 1, 3: 2, 4: 4, 12: 8}[kind]
		if size == 0 || n > len(b) {
			continue
		}
		v := e[8:]
		if size*n > 4 {
			v = b[bo.Uint32(v):]
		}
		o := make([]float64, n)
		for k := range o {
			switch kind {
			case 1:
				o[k] = float64(v[k])
			case 3:
				o[k] = float64(bo.Uint16(v[2*k:]))
			case 4:
				o[k] = float64(bo.Uint32(v[4*k:]))
			case 12:
				o[k] = math.Float64frombits(bo.Uint64(v[8*k:]))
			}
		}
		tag[id] = o
	}
	get := func(id uint16, def int) int {
		if v := tag[id]; len(v) > 0 {
			return int(v[0])
		}
		return def
	}
	d = &demTile{w: get(256, 0), h: get(257, 0)}
	compression, predictor := get(259, 1), get(317, 1)
	if get(258, 1) != 32 || get(339, 1) != 3 || get(277, 1) != 1 {
		return nil, errors.New("the TIFF file does not have one channel of 32-bit floats")
	}
	if d.w < 2 || d.h < 2 || d.w*d.h > maxPixels {
		return nil, fmt.Errorf("the TIFF file has %d x %d pixels", d.w, d.h)
	}
	if predictor != 1 && predictor != 3 || compression != 1 && compression != 8 && compression != 32946 {
		return nil, fmt.Errorf("the TIFF file has compression %d with predictor %d", compression, predictor)
	}
	tw, th, off, cnt := get(322, 0), get(323, 0), tag[324], tag[325]
	if tw == 0 {
		tw, th, off, cnt = d.w, min(d.h, get(278, d.h)), tag[273], tag[279]
	}
	if tw < 1 || th < 1 || tw*th > maxPixels {
		return nil, errors.New("the TIFF file has bad tiles")
	}
	across, down := (d.w+tw-1)/tw, (d.h+th-1)/th
	if len(off) < across*down || len(cnt) < across*down {
		return nil, errors.New("the TIFF file has missing tiles")
	}
	d.v = make([]float32, d.w*d.h)
	raw, line := make([]byte, 4*tw*th), make([]byte, 4*tw)
	for t := range across * down {
		clear(raw)
		var r io.Reader = bytes.NewReader(b[int(off[t]) : int(off[t])+int(cnt[t])])
		if compression != 1 {
			z, err := zlib.NewReader(r)
			if err != nil {
				return nil, err
			}
			r = z
		}
		x0, y0 := t%across*tw, t/across*th
		if _, err := io.ReadFull(r, raw); err != nil && !(err == io.ErrUnexpectedEOF && y0+th > d.h) { // the last strip can be short
			return nil, fmt.Errorf("TIFF tile %d: %w", t, err)
		}
		for y := range min(th, d.h-y0) {
			row := raw[4*tw*y:][:4*tw]
			order := bo
			if predictor == 3 { // differences of bytes; the most significant bytes of all pixels come first
				for i := 1; i < len(row); i++ {
					row[i] += row[i-1]
				}
				for i := range tw {
					line[4*i], line[4*i+1], line[4*i+2], line[4*i+3] = row[i], row[tw+i], row[2*tw+i], row[3*tw+i]
				}
				row, order = line, binary.BigEndian
			}
			for x := range min(tw, d.w-x0) {
				d.v[(y0+y)*d.w+x0+x] = math.Float32frombits(order.Uint32(row[4*x:]))
			}
		}
	}
	scale, tie := tag[33550], tag[33922]
	if len(scale) < 2 || len(tie) < 6 || !(scale[0] > 0) || !(scale[1] > 0) {
		return nil, errors.New("the TIFF file has no position")
	}
	d.dx, d.dy = scale[0], scale[1]
	d.west, d.north = tie[3]-tie[0]*d.dx, tie[4]+tie[1]*d.dy
	point := false
	for k := tag[34735]; len(k) >= 8; k = k[4:] { // the first group of four is the header
		if k[4] == 1025 {
			point = k[7] == 2
		}
	}
	if !point { // the position is the corner of the pixel
		d.west += d.dx / 2
		d.north -= d.dy / 2
	}
	return d, nil
}
