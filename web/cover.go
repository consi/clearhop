package web

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/consi/clearhop/link"
	"github.com/consi/clearhop/propagation"
	"github.com/consi/clearhop/ridgeline"
)

// coverQuery asks for the path loss around a place. The browser applies the antenna, the power and the receiver, so a change of
// them needs no new calculation.
type coverQuery struct {
	Site         position `json:"site"`
	Height       float64  `json:"height"`       // m above ground
	ClientHeight float64  `json:"clientHeight"` // m above ground
	Radius       float64  `json:"radius"`       // m
	GHz          float64  `json:"ghz"`
	Polarization string   `json:"polarization"`
	Noise        string   `json:"noise"`
	Model        string   `json:"model"`
	Time         float64  `json:"time"`
	Trees        string   `json:"trees"` // model, solid or none
	Quick        bool     `json:"quick"` // only the first, coarse map
}

type coverResult struct {
	Step    float64 `json:"step"` // m
	Seconds float64 `json:"seconds"`
	Rough   bool    `json:"rough,omitempty"` // the map is only a first look, so a detail map is useful at each zoom
	// For the range on a free path: the loss at 1 km without gas in dB, and the loss of the gas in dB for each km.
	Free float64 `json:"free"`
	Gas  float64 `json:"gas"`
}

// Coding of the values in a coverage map. 0 = no value.
const (
	lossStart   = 50. // dB for the value 1
	lossStep    = .6
	lossMost    = 255 // this loss or more: no radio can use it
	coverPoints = 250 // places from the centre to the edge
)

// angleCode changes an elevation in degrees to a byte. The steps are small near the horizontal, where the beams of the antennas
// are, and up to 1.4 degrees for the directions straight up and down. web/ui/src/map/coverage.ts has the other direction.
func angleCode(el float64) byte {
	return byte(128 + math.Round(math.Copysign(127*math.Sqrt(math.Min(1, math.Abs(el)/90)), el)))
}

// cover sends the map three times: first very coarse, then finer, so the browser shows a result at once.
func (q *session) cover(ctx, session context.Context, r request, run func(context.Context, request) (coverResult, error)) {
	start := time.Now()
	v, err := run(ctx, r)
	if ctx.Err() != nil && session.Err() == nil {
		err = errors.New("replaced")
	}
	v.Seconds = round(time.Since(start).Seconds(), 2)
	a := answer{ID: r.ID, Result: v}
	if err != nil {
		q.s.failed("coverage", err)
		a.Result, a.Error = nil, err.Error()
	}
	q.reply(session, a)
}

// lossGrid is the path loss in a rectangle with full precision, for isotropic antennas. The places are a number of steps from the
// site, so grids with different steps have places in common.
type lossGrid struct {
	w, h            int
	east, north     int // the first place, in steps from the site
	west, top, step float64
	samples         int // see link.Area
	rough           bool
	received, angle []float32 // dBm for a power of 0 dBm, and degrees above the horizontal
}

func (g *lossGrid) add(r link.Row) {
	if r.Index == 0 {
		g.w, g.h, g.east, g.north, g.west, g.top = len(r.Received), r.Rows, r.East, r.North, r.West, r.Northing
		g.received, g.angle = make([]float32, 0, g.w*g.h), make([]float32, 0, g.w*g.h)
	}
	g.received, g.angle = append(g.received, r.Received...), append(g.angle, r.Elevation...)
}

// known gives the values of the grid to the calculation of another grid around the same site. The grid can be incomplete. A value
// from a profile with other samples has another error, so it would be visible as a dot.
func (g *lossGrid) known(a link.Area) func(east, north int) (float32, float32, bool) {
	if g == nil || g.samples != a.Samples || g.rough != a.Rough {
		return nil
	}
	k := a.Step / g.step
	return func(e, n int) (float32, float32, bool) {
		x, y := float64(e)*k, float64(n)*k
		i, j := int(x)-g.east, g.north-int(y)
		if x != math.Trunc(x) || y != math.Trunc(y) || i < 0 || j < 0 || i >= g.w || j*g.w+i >= len(g.received) {
			return 0, 0, false
		}
		return g.received[j*g.w+i], g.angle[j*g.w+i], true
	}
}

// has reports whether the grid is complete in a window.
func (g *lossGrid) has(a link.Area) bool {
	if g == nil || g.step != a.Step || g.samples != a.Samples || len(g.received) != g.w*g.h {
		return false
	}
	b := ridgeline.Bounds{MinE: a.Center.E - a.Radius, MinN: a.Center.N - a.Radius, MaxE: a.Center.E + a.Radius, MaxN: a.Center.N + a.Radius}
	if w := a.Window; w != nil {
		b = ridgeline.Bounds{MinE: math.Max(b.MinE, w.MinE), MinN: math.Max(b.MinN, w.MinN), MaxE: math.Min(b.MaxE, w.MaxE), MaxN: math.Min(b.MaxN, w.MaxN)}
	}
	return g.west < b.MinE+g.step && g.top > b.MaxN-g.step && g.west+float64(g.w)*g.step > b.MaxE && g.top-float64(g.h)*g.step < b.MinN
}

// lossKey identifies a grid without its area.
type lossKey struct {
	query   coverQuery
	version string // of the data
}

func (s *Server) lossKey(q coverQuery) lossKey {
	q.Quick = false
	version, _, _ := s.engine.State()
	return lossKey{q, version}
}

// lossCache keeps the last grids for some minutes, so a second file or a movement of the map needs no new calculation.
type lossCache struct {
	sync.Mutex
	most  int  // places in all grids; the newest grid always stays
	views bool // keep more than one grid for each key, for different parts and steps
	grids []cachedGrid
}

type cachedGrid struct {
	key  lossKey
	grid *lossGrid
}

func (c *lossCache) get(k lossKey) *lossGrid {
	c.Lock()
	defer c.Unlock()
	for _, x := range c.grids {
		if x.key == k {
			return x.grid
		}
	}
	return nil
}

// known gives the values of all grids of a key to the calculation of another grid.
func (c *lossCache) known(k lossKey, a link.Area) func(east, north int) (float32, float32, bool) {
	c.Lock()
	defer c.Unlock()
	var l []func(int, int) (float32, float32, bool)
	for _, x := range c.grids {
		if x.key != k {
			continue
		}
		if f := x.grid.known(a); f != nil {
			l = append(l, f)
		}
	}
	if len(l) == 0 {
		return nil
	}
	return func(e, n int) (float32, float32, bool) {
		for _, f := range l {
			if v, angle, ok := f(e, n); ok {
				return v, angle, true
			}
		}
		return 0, 0, false
	}
}

func (c *lossCache) put(k lossKey, g *lossGrid) {
	c.Lock()
	defer c.Unlock()
	l, n := []cachedGrid{{k, g}}, len(g.received)
	for _, x := range c.grids {
		if n += len(x.grid.received); x.key == k && !c.views {
			n -= len(x.grid.received)
		} else if n <= c.most {
			l = append(l, x)
		}
	}
	c.grids = l
}

// drop removes a grid if it is still there. Without a grid, it removes all.
func (c *lossCache) drop(g *lossGrid) {
	c.Lock()
	defer c.Unlock()
	c.grids = slices.DeleteFunc(c.grids, func(x cachedGrid) bool { return g == nil || x.grid == g })
}

// prepare examines a query and returns the settings of the calculation without a step.
func (s *Server) prepare(p coverQuery) (tx link.Site, radio link.Radio, area link.Area, err error) {
	at, err := p.Site.point()
	if err != nil {
		return
	}
	if !(p.Radius >= 100 && p.Radius <= 60e3) {
		return tx, radio, area, errors.New("the radius must be from 0.1 to 60 km")
	}
	if !(p.Height >= 0 && p.Height <= 500 && p.ClientHeight >= 0 && p.ClientHeight <= 500) {
		return tx, radio, area, errors.New("the antenna heights must be from 0 to 500 m")
	}
	if radio, err = s.radio(p.GHz, p.Polarization, p.Noise, p.Model, p.Time, p.Trees); err != nil {
		return
	}
	radio.MHz = 1 // not important for the loss
	cur := s.st.Cursor()
	defer cur.Close()
	v, err := cur.At(at)
	if err == nil && !v.HasData() {
		err = errors.New("there is no terrain data at the site")
	}
	step := math.Max(1, math.Round(p.Radius/coverPoints))
	return link.Site{Point: at, Height: p.Height}, radio, link.Area{Center: at, Radius: p.Radius, Step: step, Receiver: link.Site{Height: p.ClientHeight}, Samples: usualSamples, Relief: s.engine.Relief, Workers: max(1, runtime.GOMAXPROCS(0)-2)}, err
}

// The error of a map depends on the samples of each path, see link.Area. The user can wait for a file.
const (
	usualSamples = 800
	fineSamples  = 2000
	fileSamples  = 3000
)

// roughRadius is the largest radius in m for which the complete map reads the blocks at all receivers. In a larger circle there
// are too many of them, so only the detail maps do it.
const roughRadius = 12e3

func (q *session) runCover(ctx context.Context, r request) (o coverResult, err error) {
	var p coverQuery
	if err := json.Unmarshal(r.Params, &p); err != nil {
		return o, err
	}
	tx, radio, area, err := q.s.prepare(p)
	if err != nil {
		return o, err
	}
	o.Free, o.Gas = round(propagation.FreeSpace(1, radio.GHz), 2), propagation.GasAttenuation(radio.GHz, propagation.StandardAir)
	steps := []float64{8, 2, 1}
	if p.Quick {
		steps = steps[:1]
	}
	var last *lossGrid
	for i, k := range steps {
		a := area
		a.Step *= k
		a.Rough = i < 2 || a.Radius > roughRadius
		a.Known = last.known(a)
		g := &lossGrid{step: a.Step, samples: a.Samples, rough: a.Rough}
		// the parts of the work in the three passes
		from, to := [3]float64{0, .02, .25}[i], [3]float64{.02, .25, 1}[i]
		if p.Quick {
			from, to = 0, 1
		}
		// The first map is ready in a moment, so it does not wait for the long calculations of other users.
		room := q.s.covers
		if i == 0 {
			room = q.s.previews
		}
		done, err := q.turn(ctx, r.ID, room)
		if err != nil {
			return o, err
		}
		err = q.sendCover(ctx, uint32(r.ID), byte(i), tx, radio, a, g, func(v float64) { q.progress(r.ID, from+(to-from)*v) })
		done()
		if err != nil {
			return o, err
		}
		last, o.Step, o.Rough = g, a.Step, a.Rough
	}
	return o, nil
}

// detailQuery asks for more places in a part of the map.
type detailQuery struct {
	coverQuery
	Window [4]float64 `json:"window"` // west, south, east, north
	Step   float64    `json:"step"`   // m, the useful distance between places
}

const (
	passDetail = 3
	mostPlaces = 300e3 // in a detail map
	stepRound  = 1.42  // also in ui/src/map/coverage.ts
	mostExport = 36e6  // in a file
	mostRows   = 5e6   // in a CSV file
)

// limit applies a window to an area. It returns the size of the part.
func (p *detailQuery) limit(a *link.Area) (width, height float64, err error) {
	b := ridgeline.Bounds{MinE: p.Window[0], MinN: p.Window[1], MaxE: p.Window[2], MaxN: p.Window[3]}
	if !(b.MaxE > b.MinE && b.MaxN > b.MinN) || !(p.Step > 0) {
		return 0, 0, errors.New("the part of the map is not correct")
	}
	a.Window = &b
	return math.Min(b.MaxE-b.MinE, 2*a.Radius), math.Min(b.MaxN-b.MinN, 2*a.Radius), nil
}

func (q *session) runDetail(ctx context.Context, r request) (o coverResult, err error) {
	var p detailQuery
	if err := json.Unmarshal(r.Params, &p); err != nil {
		return o, err
	}
	tx, radio, area, err := q.s.prepare(p.coverQuery)
	if err != nil {
		return o, err
	}
	w, h, err := p.limit(&area)
	if err != nil {
		return o, err
	}
	// The nearest one of the usual step divided by 2, 4, 8 and so on, so the maps before and after a zoom have places in common.
	for area.Samples = fineSamples; area.Step > p.Step*stepRound && area.Step >= 2 && 4*w*h/(area.Step*area.Step) <= mostPlaces; {
		area.Step /= 2
	}
	done, err := q.turn(ctx, r.ID, q.s.covers)
	if err != nil {
		return o, err
	}
	defer done()
	// A movement of the map or a zoom calculates only the new places.
	key := q.s.lossKey(p.coverQuery)
	area.Known = q.details.known(key, area)
	g := &lossGrid{step: area.Step, samples: area.Samples}
	err = q.sendCover(ctx, uint32(r.ID), passDetail, tx, radio, area, g, func(v float64) { q.progress(r.ID, v) })
	if len(g.received) > 0 { // also a part of the map is useful for the next one
		q.details.put(key, g)
	}
	return coverResult{Step: area.Step}, err
}

// waiting is the progress of a call that waits for the calculations of other users.
const waiting = -1

// turn waits for a place in a room and returns a function that gives it back. The places go to the calls in their sequence. The
// browser gets a message if it must wait.
func (q *session) turn(ctx context.Context, id int, room chan struct{}) (done func(), err error) {
	done = func() { <-room }
	select {
	case room <- struct{}{}:
		return done, nil
	default:
		q.progress(id, waiting)
	}
	select {
	case room <- struct{}{}:
		q.progress(id, 0)
		return done, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// packers keeps the compressors, because a new one needs 1 MB of memory.
var packers = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(nil, 6)
	return w
}}

// sendCover sends one map in parts of some rows.
func (q *session) sendCover(ctx context.Context, id uint32, pass byte, tx link.Site, radio link.Radio, area link.Area, g *lossGrid, progress func(float64)) error {
	var loss, angle []byte
	first, rows, width := 0, 0, 0
	last := time.Now()
	var west, north float64
	noise := radio.Sensitivity()
	flush := func() error {
		if rows == 0 {
			return nil
		}
		le := binary.LittleEndian
		b := append(le.AppendUint32([]byte{msgCover}, id), pass)
		for _, v := range []float64{west, north, area.Step, noise} {
			b = le.AppendUint64(b, math.Float64bits(v))
		}
		for _, v := range []int{width, g.h, first, rows} {
			b = le.AppendUint16(b, uint16(v))
		}
		z := bytes.NewBuffer(b)
		w := packers.Get().(*flate.Writer)
		w.Reset(z)
		w.Write(loss)
		w.Write(angle)
		w.Close()
		packers.Put(w)
		first, rows, loss, angle, last = first+rows, 0, loss[:0], angle[:0], time.Now()
		progress(float64(first) / float64(g.h))
		return q.send(ctx, websocket.MessageBinary, z.Bytes())
	}
	for row, err := range link.Cover(ctx, q.s.st, tx, radio, area) {
		if err != nil {
			return err
		}
		if width = len(row.Received); row.Index == 0 {
			west, north = row.West, row.Northing
		}
		g.add(row)
		var a, b byte // differences to the west compress better
		for i, v := range row.Received {
			var x, y byte
			if !math.IsNaN(float64(v)) {
				x = byte(math.Max(1, math.Min(lossMost, math.Round((-float64(v)-lossStart)/lossStep)+1)))
				y = angleCode(float64(row.Elevation[i]))
			}
			loss, angle = append(loss, x-a), append(angle, y-b)
			a, b = x, y
		}
		if rows++; len(loss) > 24<<10 || time.Since(last) > 120*time.Millisecond {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}
