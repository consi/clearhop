package ridgeline

import (
	"encoding/binary"
	"math"
)

// SourceKind tells where the heights of a cell came from.
type SourceKind uint8

const (
	NoData      SourceKind = iota // outside the covered area; heights are filler
	LidarEVRF                     // airborne lidar in EVRF2007
	LidarKRON                     // airborne lidar converted from KRON86
	Photo                         // photogrammetry
	GlobalModel                   // e.g. Copernicus GLO-30
	Water                         // open water
)

func (k SourceKind) String() string {
	if int(k) < 6 {
		return [...]string{"no data", "lidar EVRF2007", "lidar KRON86", "photogrammetry", "global model", "water"}[k]
	}
	return "unknown"
}

// Source describes one survey. Errors are one sigma in centimetres.
type Source struct {
	Kind         SourceKind
	Year         int
	StepCM       int // grid step of the original
	SigmaTerrain int
	SigmaSurface int
	SigmaDatum   int // added by the height system conversion
	ID           string
	License      string
}

// Sigma returns the combined ground error in centimetres, +Inf when there is no data.
func (s *Source) Sigma() float64 {
	if s.Kind == NoData {
		return math.Inf(1)
	}
	return math.Hypot(float64(s.SigmaTerrain), float64(s.SigmaDatum))
}

// sigmaSurface returns the combined obstacle error in centimetres.
func (s *Source) sigmaSurface() float64 {
	return math.Hypot(float64(s.SigmaSurface), float64(s.SigmaDatum))
}

const noSecond = 0xff

type sourceMap struct {
	src     []Source
	a, b    []uint8        // main and second source of each block
	mask    map[int]uint64 // 8 m cells of the second source
	errCode []uint8        // ground sigma of the block incl. codec loss
}

func encodeSigma(cm float64) uint8 {
	if math.IsInf(cm, 1) {
		return 255
	}
	return uint8(math.Max(0, math.Min(254, math.Ceil(16*math.Log2(math.Max(cm, 1))-1e-9))))
}
func decodeSigma(c uint8) float64 { return sigmas[c] }

// sigmas has the values of all codes, because each sample of a profile needs one.
var sigmas = func() (o [256]float64) {
	for i := range o {
		o[i] = math.Exp2(float64(i) / 16)
	}
	o[255] = math.Inf(1)
	return
}()

func (z *sourceMap) id(k, x, y int) uint8 {
	if z.b[k] != noSecond && z.mask[k]>>(y>>3*8+x>>3)&1 == 1 {
		return z.b[k]
	}
	return z.a[k]
}

func readSource(o []byte) (s Source, rest []byte) {
	u := func() int { x, q := binary.Uvarint(o); o = o[q:]; return int(x) }
	str := func() string { q := u(); s := string(o[:q]); o = o[q:]; return s }
	s.Kind = SourceKind(o[0])
	o = o[1:]
	s.Year, s.StepCM, s.SigmaTerrain, s.SigmaSurface, s.SigmaDatum = u(), u(), u(), u(), u()
	s.ID, s.License = str(), str()
	return s, o
}

// appendSource is the inverse of readSource.
func appendSource(o []byte, s Source) []byte {
	o = append(o, byte(s.Kind))
	for _, x := range []int{s.Year, s.StepCM, s.SigmaTerrain, s.SigmaSurface, s.SigmaDatum} {
		o = binary.AppendUvarint(o, uint64(x))
	}
	for _, t := range []string{s.ID, s.License} {
		o = append(binary.AppendUvarint(o, uint64(len(t))), t...)
	}
	return o
}

func parseSources(d []byte, n, w int) (z *sourceMap, err error) {
	defer guard(&err, "source map")
	o, err := inflate(d)
	if err != nil {
		return nil, err
	}
	z = &sourceMap{mask: map[int]uint64{}}
	c := int(o[0])
	o = o[1:]
	for range c {
		var s Source
		s, o = readSource(o)
		z.src = append(z.src, s)
	}
	for _, p := range []*[]uint8{&z.a, &z.b, &z.errCode} {
		*p = make([]uint8, n)
		for k := range *p {
			(*p)[k] = o[k]
			if k >= w {
				(*p)[k] += (*p)[k-w]
			}
		}
		o = o[n:]
	}
	for k, b := range z.b {
		if int(z.a[k]) >= c || b != noSecond && int(b) >= c {
			return nil, corrupt("source map: block %d points to a missing source", k)
		}
		if b != noSecond {
			z.mask[k] = binary.LittleEndian.Uint64(o)
			o = o[8:]
		}
	}
	return z, nil
}

func (z *sourceMap) bytes(w int) []byte {
	o := []byte{byte(len(z.src))}
	for _, s := range z.src {
		o = appendSource(o, s)
	}
	for _, p := range [][]uint8{z.a, z.b, z.errCode} {
		for k, v := range p {
			if k >= w {
				v -= p[k-w]
			}
			o = append(o, v)
		}
	}
	for k, b := range z.b {
		if b != noSecond {
			o = binary.LittleEndian.AppendUint64(o, z.mask[k])
		}
	}
	return deflated(o)
}
