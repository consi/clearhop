package web

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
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

// mostRadius is the largest radius of a coverage in m. It is more than the radio horizon of a mast of 200 m on the highest mountains.
const mostRadius = 250e3

// coverPoints is the number of places from the centre to the edge of a usual map.
const coverPoints = 250

// Coding of the values in a coverage map. A map has only the excess loss: without the free space and the gas, because the browser
// adds them for each pixel. So large steps are not visible on open land, where only the distance changes the loss.
const (
	excessStart = -40. // dB for the value 1; 0 = no value
	excessUnit  = .02  // dB, the smallest step. All steps are a multiple of it
	angleMost   = 511  // the value for straight up, from the value angleZero
	angleZero   = 512
)

// excessStep returns the step in dB for a map. The first maps are only for a moment, so they are small and arrive fast. A map of a
// small part gets small steps, because there one step would be a large area with a visible edge.
func excessStep(pass byte, step float64) float64 {
	switch pass {
	case 0:
		return .6
	case 1:
		return .2
	case passDetail:
		return excessUnit * math.Max(1, math.Min(5, math.Round(step/2.5)))
	}
	return .1
}

// angleCode changes an elevation in degrees to a number from 1 to 1023. The steps are small near the horizontal, where the beams
// of the antennas are. web/ui/src/map/coverage.ts has the other direction.
func angleCode(el float64) int {
	return angleZero + int(math.Round(math.Copysign(angleMost*math.Sqrt(math.Min(1, math.Abs(el)/90)), el)))
}

// planes has a sequence of values as the differences to the value before, with the high bytes and the low bytes separate. So
// the high bytes are almost all 0, and need no space after the compression.
type planes struct{ high, low []byte }

func (o *planes) add(difference int) {
	v := uint16(difference<<1) ^ uint16(int16(difference)>>15) // small numbers for both signs
	o.high, o.low = append(o.high, byte(v>>8)), append(o.low, byte(v))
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
	unit            float64 // step of the excess loss in the messages, dB
	w, h            int
	east, north     int // the first place, in steps from the site
	west, top, step float64
	samples         int // see link.Area
	rough           bool
	received, angle []float32 // dBm for a power of 0 dBm, and degrees above the horizontal
	// For a map that went to a browser: its number, its pass, and the rows that are certainly there.
	id   uint32
	pass byte
	sent int
}

func (g *lossGrid) add(r link.Row) {
	if r.Index == 0 {
		g.w, g.h, g.east, g.north, g.west, g.top = len(r.Received), r.Rows, r.East, r.North, r.West, r.Northing
		g.received, g.angle = make([]float32, 0, g.w*g.h), make([]float32, 0, g.w*g.h)
	}
	g.received, g.angle = append(g.received, r.Received...), append(g.angle, r.Elevation...)
}

// shared returns the columns and the rows of another grid whose places are also in the sent rows of g.
func (g *lossGrid) shared(o *lossGrid) (columns, rows []bool) {
	k := o.step / g.step
	columns, rows = make([]bool, o.w), make([]bool, o.h)
	for i := range columns {
		x := float64(o.east+i) * k
		columns[i] = x == math.Trunc(x) && int(x) >= g.east && int(x) < g.east+g.w
	}
	for j := range rows {
		y := float64(o.north-j) * k
		rows[j] = y == math.Trunc(y) && int(y) <= g.north && int(y) > g.north-g.sent
	}
	return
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

// base returns the grid that has the most places of an area, from those with the given numbers and step of the excess loss.
func (c *lossCache) base(k lossKey, a link.Area, unit float64, ids []uint32) (best *lossGrid) {
	c.Lock()
	defer c.Unlock()
	most := 0.
	for _, x := range c.grids {
		g, w := x.grid, a.Window
		if x.key != k || g.sent == 0 || g.unit != unit || !slices.Contains(ids, g.id) || g.known(a) == nil {
			continue
		}
		width := math.Min(w.MaxE, g.west+float64(g.w)*g.step) - math.Max(w.MinE, g.west)
		height := math.Min(w.MaxN, g.top) - math.Max(w.MinN, g.top-float64(g.sent)*g.step)
		part := math.Min(1, a.Step/g.step) // of the places on an axis
		if n := math.Max(0, width) * math.Max(0, height) * part * part; n > most {
			most, best = n, g
		}
	}
	return best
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
	if !(p.Radius >= 100 && p.Radius <= mostRadius) {
		return tx, radio, area, fmt.Errorf("the radius must be from 0.1 to %g km", mostRadius/1000)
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
		g := &lossGrid{step: a.Step, samples: a.Samples, rough: a.Rough, id: uint32(r.ID), pass: byte(i)}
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
		err = q.sendCover(ctx, tx, radio, a, g, last, func(v float64) { q.progress(r.ID, from+(to-from)*v) })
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
	q.mu.Lock()
	base := q.details.base(key, area, excessStep(passDetail, area.Step), q.held)
	q.mu.Unlock()
	if all := area.Known; base != nil { // the browser copies the places of the base, so they must have the same values here
		first := base.known(area)
		area.Known = func(e, n int) (float32, float32, bool) {
			if v, angle, ok := first(e, n); ok {
				return v, angle, true
			}
			return all(e, n)
		}
	}
	g := &lossGrid{step: area.Step, samples: area.Samples, id: uint32(r.ID), pass: passDetail}
	err = q.sendCover(ctx, tx, radio, area, g, base, func(v float64) { q.progress(r.ID, v) })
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

// mostBases is the number of detail maps that can be a base for the next one. The browser keeps one more, because the first rows
// of the next map remove the oldest one there. Also in ui/src/map/rows.ts.
const mostBases = 5

// sendRows sends some rows of a map. The browser must have the same bases as q.held, so no rows of a stopped map can follow the
// first rows of the next one: begin stops the old map before the new one starts, and the lock keeps the test and the sending
// together.
func (q *session) sendRows(ctx context.Context, g *lossGrid, b []byte, end int) error {
	q.maps.Lock()
	defer q.maps.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := q.send(ctx, websocket.MessageBinary, b); err != nil {
		return err
	}
	if g.sent = end; g.pass == passDetail {
		q.mu.Lock()
		defer q.mu.Unlock()
		if !slices.Contains(q.held, g.id) {
			q.held = append(q.held, g.id)
			q.held = q.held[max(0, len(q.held)-mostBases):]
		}
	}
	return nil
}

// packers keeps the compressors, because a new one needs 1 MB of memory.
var packers = sync.Pool{New: func() any {
	w, _ := flate.NewWriter(nil, 6)
	return w
}}

// sendCover sends one map in parts of some rows. The browser already has the places that are in the base, so they are not in the
// messages. The base can be nil. A base with another step of the excess loss is not useful, because its places have another rounding.
func (q *session) sendCover(ctx context.Context, tx link.Site, radio link.Radio, area link.Area, g, base *lossGrid, progress func(float64)) error {
	var loss, angle planes
	var columns, known []bool
	rows := 0
	last := time.Now()
	g.unit = excessStep(g.pass, area.Step)
	free, gas := propagation.FreeSpace(1, radio.GHz), propagation.GasAttenuation(radio.GHz, propagation.StandardAir)
	noise := radio.Sensitivity()
	flush := func() error {
		if rows == 0 {
			return nil
		}
		le := binary.LittleEndian
		b := append(le.AppendUint32([]byte{msgCover}, g.id), g.pass)
		for _, v := range []float64{g.west, g.top, area.Step, noise, free, gas, g.unit} {
			b = le.AppendUint64(b, math.Float64bits(v))
		}
		for _, v := range []int{g.w, g.h, g.sent, rows} {
			b = le.AppendUint16(b, uint16(v))
		}
		if known != nil {
			b = append(le.AppendUint32(b, base.id), base.pass)
		} else {
			b = append(b, 0, 0, 0, 0, 0)
		}
		z := bytes.NewBuffer(b)
		w := packers.Get().(*flate.Writer)
		w.Reset(z)
		for _, p := range [][]byte{loss.high, loss.low, angle.high, angle.low} {
			w.Write(p)
		}
		w.Close()
		packers.Put(w)
		if err := q.sendRows(ctx, g, z.Bytes(), g.sent+rows); err != nil {
			return err
		}
		rows, last = 0, time.Now()
		for _, p := range []*planes{&loss, &angle} {
			p.high, p.low = p.high[:0], p.low[:0]
		}
		progress(float64(g.sent) / float64(g.h))
		return nil
	}
	for row, err := range link.Cover(ctx, q.s.st, tx, radio, area) {
		if err != nil {
			return err
		}
		if g.add(row); row.Index == 0 && base != nil && base.id != 0 && base.unit == g.unit && base.known(area) != nil {
			columns, known = base.shared(g)
		}
		old := known != nil && known[row.Index]
		var a, b int // differences to the west compress better
		for i, v := range row.Received {
			var x, y int
			if !math.IsNaN(float64(v)) {
				km := math.Hypot(float64(row.East+i), float64(row.North)) * area.Step / 1000
				excess := -float64(v) - free - 20*math.Log10(km) - gas*km
				x = 1 + int(math.Max(0, math.Min(20000, math.Round((excess-excessStart)/g.unit))))
				y = angleCode(float64(row.Elevation[i]))
			}
			if !old || !columns[i] {
				loss.add(x - a)
				angle.add(y - b)
			}
			a, b = x, y
		}
		if rows++; len(loss.low) > 24<<10 || time.Since(last) > 120*time.Millisecond {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}
