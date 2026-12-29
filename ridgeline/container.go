package ridgeline

import (
	"bytes"
	"compress/flate"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"io"
)

const headerFixed = 40

// header holds the fields at the start of each LPB1 file. A file with vector data has a size of 0 x 0 blocks.
type header struct {
	w, h   int // blocks
	om     int // lowest obstacle that the file contains, cm
	e0, n0 int // centre of cell (0,0), the north-west corner
	cellMM int
}

type checkedSection struct {
	Section
	sum uint32
}

func (s checkedSection) check() error {
	if crc32.ChecksumIEEE(s.Data) != s.sum {
		return corrupt("section %s checksum", s.Tag)
	}
	return nil
}
func headerCRC(h []byte) uint32 {
	return crc32.Update(crc32.ChecksumIEEE(h[:28]), crc32.IEEETable, h[32:])
}

// lazySection is the size from which a checksum is examined only on request.
const lazySection = 1 << 20

// parseContainer reads the header and the section table. An unknown section with an upper-case first letter is an error. All
// other unknown sections are optional. With full set, it examines the checksums of all sections, also of the large ones.
func parseContainer(d []byte, critical []string, full bool) (h header, sec map[string][]byte, all []checkedSection, err error) {
	le := binary.LittleEndian
	fail := func(e error) (header, map[string][]byte, []checkedSection, error) { return header{}, nil, nil, e }
	if len(d) < headerFixed || string(d[:4]) != "LPB1" {
		return fail(corrupt("not an LPB1 file"))
	}
	if d[4] != 1 {
		return fail(fmt.Errorf("%w: LPB1 version %d.%d", ErrVersion, d[4], d[5]))
	}
	hn := headerFixed + 16*int(d[27])
	if len(d) < hn || headerCRC(d[:hn]) != le.Uint32(d[28:]) {
		return fail(corrupt("header checksum"))
	}
	if int(le.Uint32(d[20:])) != len(d) {
		return fail(corrupt("file is %d bytes, header says %d", len(d), le.Uint32(d[20:])))
	}
	h = header{int(le.Uint16(d[6:])), int(le.Uint16(d[8:])), int(le.Uint16(d[10:])), int(int32(le.Uint32(d[12:]))), int(int32(le.Uint32(d[16:]))), int(le.Uint16(d[24:]))}
	sec = map[string][]byte{}
	for i := headerFixed; i < hn; i += 16 {
		tag, o, n := string(d[i:i+4]), uint64(le.Uint32(d[i+4:])), uint64(le.Uint32(d[i+8:]))
		if o+n > uint64(len(d)) {
			return fail(corrupt("section %s lies outside the file", tag))
		}
		s := checkedSection{Section{tag, d[o : o+n : o+n]}, le.Uint32(d[i+12:])}
		if full || n < lazySection {
			if err := s.check(); err != nil {
				return fail(err)
			}
		}
		known := false
		for _, t := range critical {
			known = known || t == tag
		}
		if known {
			sec[tag] = s.Data
		} else if tag[0] >= 'A' && tag[0] <= 'Z' {
			return fail(fmt.Errorf("%w: unknown critical section %s", ErrVersion, tag))
		}
		all = append(all, s)
	}
	for _, t := range critical {
		if sec[t] == nil {
			return fail(corrupt("section %s is missing", t))
		}
	}
	return h, sec, all, nil
}

// buildContainer is the inverse of parseContainer.
func buildContainer(f header, sec []Section) []byte {
	le := binary.LittleEndian
	hn := headerFixed + 16*len(sec)
	n := hn
	for _, s := range sec {
		n += len(s.Data)
	}
	h := make([]byte, hn, n)
	copy(h, "LPB1")
	h[4] = 1
	le.PutUint16(h[6:], uint16(f.w))
	le.PutUint16(h[8:], uint16(f.h))
	le.PutUint16(h[10:], uint16(f.om))
	le.PutUint32(h[12:], uint32(int32(f.e0)))
	le.PutUint32(h[16:], uint32(int32(f.n0)))
	le.PutUint32(h[20:], uint32(n))
	le.PutUint16(h[24:], uint16(f.cellMM))
	h[26], h[27] = 10, byte(len(sec)) // heights in units of 10 mm
	le.PutUint16(h[32:], 2180)        // EPSG code of the coordinates
	le.PutUint16(h[34:], 9651)        // EPSG code of the heights
	off := hn
	for i, s := range sec {
		p := h[headerFixed+16*i:]
		copy(p[:4], s.Tag)
		le.PutUint32(p[4:], uint32(off))
		le.PutUint32(p[8:], uint32(len(s.Data)))
		le.PutUint32(p[12:], crc32.ChecksumIEEE(s.Data))
		off += len(s.Data)
	}
	le.PutUint32(h[28:], headerCRC(h))
	for _, s := range sec {
		h = append(h, s.Data...)
	}
	return h
}

// inflate decompresses b. The limit protects against damaged input.
func inflate(b []byte) ([]byte, error) {
	o, err := io.ReadAll(io.LimitReader(flate.NewReader(bytes.NewReader(b)), 64<<20))
	if err != nil {
		return nil, corrupt("%v", err)
	}
	return o, nil
}

// deflated is the inverse of inflate.
func deflated(b []byte) []byte {
	var o bytes.Buffer
	w, _ := flate.NewWriter(&o, flate.BestCompression) // an error is possible only for a bad level
	w.Write(b)
	w.Close()
	return o.Bytes()
}
