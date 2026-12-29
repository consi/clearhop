package link

import (
	"cmp"
	"context"
	"errors"
	"iter"
	"math"
	"runtime"
	"slices"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

// Area describes a coverage calculation.
type Area struct {
	Center   ridgeline.Point
	Radius   float64 // m
	Step     float64 // distance between receivers, m
	Receiver Site    // height, antenna and feeder of all receivers; the antennas point at the sector
	Workers  int     // 0 = one for each processor
	// Samples limits the heights that the calculation reads on each path. They are 1 to 4 m apart, so a path of more than 4 m x
	// Samples has more of them. 0 = 800. Fewer heights miss obstacles, so the result is too good. RMS error against heights with a
	// distance of 1 m, in dB, on real data around a town:
	//
	//	                  800    2000   3000
	//	1.5 to 6 km       3.1    2.0    1.7
	//	7 to 25 km        3.0    3.0    3.0
	Samples int
	// Window limits the calculation to a part of the circle. The places do not move.
	Window *ridgeline.Bounds
	// Known gives values that the caller has from a coarser map of the same area, or false. The place is a number of steps to
	// the east and to the north of the centre. All workers call it at the same time.
	Known func(east, north int) (received, elevation float32, ok bool)
}

// Row is one row of a coverage map, from west to east. Received is in dBm, NaN outside the circle or without data.
type Row struct {
	Index    int     // 0 is the north row
	Rows     int     // number of all rows
	East     int     // place of the first point: steps from the centre to the east
	North    int     // place of the row: steps from the centre to the north
	West     float64 // easting of the first point
	Northing float64
	Received []float32
	// Elevation is the direction from the sector to each receiver, degrees above the horizontal. With an isotropic sector, this and
	// Received are sufficient to apply any antenna later, without a new calculation.
	Elevation []float32
}

// Cover calculates the received power around a sector. If the radio has no climate, it uses the climate of the store. The rows
// come from north to south. If the loop ends early, all work stops before Cover returns.
func Cover(ctx context.Context, st *ridgeline.Store, tx Site, r Radio, a Area) iter.Seq2[Row, error] {
	return func(yield func(Row, error) bool) {
		if err := r.check(); err != nil {
			yield(Row{}, err)
			return
		}
		if !(a.Step >= 1) || !(a.Radius >= a.Step) || a.Radius/a.Step > 20000 {
			yield(Row{}, errors.New("the step must be 1 m or more, and not more than the radius"))
			return
		}
		var err error
		if r.Climate == nil {
			if r.Climate, err = st.Climate(); err != nil {
				yield(Row{}, errors.Join(ErrNoClimate, err))
				return
			}
		}
		if _, r.Radius, err = r.climateAt(a.Center); err != nil {
			yield(Row{}, err)
			return
		}
		span, ok := a.span()
		if !ok {
			yield(Row{}, errors.New("this part of the map is not in the circle"))
			return
		}
		n := a.Workers
		if n <= 0 {
			n = runtime.GOMAXPROCS(0)
		}
		ctx, cancel := context.WithCancel(ctx)
		// The rows go out in bands. The workers calculate squares of a band, because the paths to neighbouring places go through the
		// same blocks. With complete rows, the blocks do not fit into the cache, and each one is decoded again and again.
		side := max(4, min(8, int(squareSize/a.Step))) // larger squares are not faster, and the rows come later
		width, height := span.east-span.west+1, span.north-span.south+1
		type band struct {
			rows []Row
			errs []error // of each square
			left sync.WaitGroup
		}
		type job struct {
			*band
			square int
		}
		jobs, queue := make(chan job, n), make(chan *band, 2) // the queue limits the rows in memory
		var wg sync.WaitGroup
		defer wg.Wait()
		defer cancel()
		for range n {
			wg.Add(1)
			go func() {
				defer wg.Done()
				w := worker{engine: newEngine(st.Cursor(), r), tx: tx, a: a}
				defer w.c.Close()
				for j := range jobs {
					j.errs[j.square] = w.square(ctx, j.rows, j.square*side, min((j.square+1)*side, width))
					j.left.Done()
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(jobs)
			defer close(queue)
			for first := 0; first < height; first += side {
				b := &band{rows: make([]Row, min(side, height-first)), errs: make([]error, (width+side-1)/side)}
				for i := range b.rows {
					north := span.north - first - i
					b.rows[i] = Row{Index: first + i, Rows: height, East: span.west, North: north, West: a.Center.E + float64(span.west)*a.Step, Northing: a.Center.N + float64(north)*a.Step, Received: make([]float32, width), Elevation: make([]float32, width)}
				}
				b.left.Add(len(b.errs))
				select {
				case queue <- b:
				case <-ctx.Done():
					return
				}
				for i := range b.errs {
					jobs <- job{b, i} // the workers take all jobs, also after the end of the context
				}
			}
		}()
		for b := range queue {
			b.left.Wait()
			if i := slices.IndexFunc(b.errs, func(err error) bool { return err != nil }); i >= 0 {
				yield(Row{}, b.errs[i])
				return
			}
			for _, row := range b.rows {
				if !yield(row, nil) {
					return
				}
			}
		}
		if err := ctx.Err(); err != nil {
			yield(Row{}, err)
		}
	}
}

// squareSize is the largest side in m of the squares of places that one worker calculates.
const squareSize = 2000

type worker struct {
	*engine
	tx  Site
	a   Area
	buf []ridgeline.Sample
}

// span has the first and the last place on each axis, in steps from the centre.
type span struct{ west, east, south, north int }

func (a *Area) span() (span, bool) {
	h := int(a.Radius / a.Step)
	o := span{-h, h, -h, h}
	if b := a.Window; b != nil {
		steps := func(v float64) float64 { return math.Max(float64(-h-1), math.Min(float64(h+1), v/a.Step)) }
		o.west, o.east = max(-h, int(math.Ceil(steps(b.MinE-a.Center.E)))), min(h, int(math.Floor(steps(b.MaxE-a.Center.E))))
		o.south, o.north = max(-h, int(math.Ceil(steps(b.MinN-a.Center.N)))), min(h, int(math.Floor(steps(b.MaxN-a.Center.N))))
	}
	return o, o.west <= o.east && o.south <= o.north
}

// square calculates the places from one column to another one in some rows.
func (w *worker) square(ctx context.Context, rows []Row, from, to int) error {
	for _, o := range rows {
		if err := ctx.Err(); err != nil {
			return err
		}
		for i := from; i < to; i++ {
			if w.a.Known != nil {
				if v, el, ok := w.a.Known(o.East+i, o.North); ok {
					o.Received[i], o.Elevation[i] = v, el
					continue
				}
			}
			v, el, err := w.received(ctx, ridgeline.Point{E: o.West + float64(i)*w.a.Step, N: o.Northing})
			if err != nil {
				return err
			}
			o.Received[i], o.Elevation[i] = float32(v), float32(el)
		}
	}
	return nil
}

// received returns the power at one receiver and its elevation. It uses a coarser profile than Evaluate on long paths.
func (w *worker) received(ctx context.Context, p ridgeline.Point) (power, elevation float64, err error) {
	if w.a.Center.Dist(p) > w.a.Radius {
		return math.NaN(), 0, nil
	}
	d := w.tx.Point.Dist(p)
	if d < 1 {
		return math.NaN(), 0, nil
	}
	if end, err := w.c.At(p); err != nil || !end.HasData() { // before the long work
		return math.NaN(), 0, err
	}
	if err := w.profile(ctx, p, d); err != nil {
		return 0, 0, err
	}
	n := len(w.buf) - 1
	if !w.buf[0].HasData() || !w.buf[n].HasData() {
		return math.NaN(), 0, nil
	}
	rx := &w.a.Receiver
	az, el := azimuth(w.tx.Point, p), (math.Atan((w.buf[n].Terrain+rx.Height-w.buf[0].Terrain-w.tx.Height)/d)-d/2/(w.r.Radius*1000))*180/math.Pi
	g, gt := 0., gain(&w.tx, az, el)
	if rx.Antenna != nil {
		g = rx.Antenna.Gain(0, 0)
	}
	l, err := w.loss(ctx, w.buf, w.tx.Height, rx.Height, gt, g)
	if err != nil {
		return 0, 0, err
	}
	return w.tx.Power - w.tx.Feeder + gt - l.Total() + g - rx.Feeder, el, nil
}

// profile reads the heights of the path to p. Paths for which Samples gives a distance of 4 m or more use sketches of the blocks.
// The sites are always exact.
func (w *worker) profile(ctx context.Context, p ridgeline.Point, d float64) (err error) {
	step := max(1, d/float64(cmp.Or(w.a.Samples, 800)))
	w.bands = w.bands[:0]
	if step < ridgeline.SketchStep {
		w.buf, err = w.c.AppendProfile(ctx, w.buf[:0], w.tx.Point, p, step)
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	w.buf = w.buf[:0]
	step = ridgeline.SketchStep // more would not see all obstacles
	n := int(math.Ceil(d/step - 1e-9))
	for i := range n + 1 {
		at := min(d, float64(i)*step)
		q := w.tx.Point.Lerp(p, at/d)
		var s ridgeline.SketchSample
		if i == 0 || i == n {
			s.Sample, err = w.c.At(q)
		} else {
			s, err = w.c.Sketch(q)
		}
		if err != nil {
			return err
		}
		s.Dist = at
		w.buf, w.bands = append(w.buf, s.Sample), append(w.bands, bands{float32(s.Class), float32(s.Density)})
	}
	return nil
}
