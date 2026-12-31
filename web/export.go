package web

import (
	"archive/zip"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/consi/clearhop/link"
	"github.com/consi/clearhop/ridgeline"
)

// exportQuery asks for a file with a link or with the coverage of a sector.
type exportQuery struct {
	Format string     `json:"format"`
	Link   *linkQuery `json:"link"`
	Cover  *struct {
		coverQuery              // the values that all sectors have; the sectors have the place, the height, the radius and the channel
		Sectors    []sectorSite `json:"sectors"`
		ClientDB   float64      `json:"clientGain"`
		ClientDBm  float64      `json:"clientPower"`
		ClientLoss float64      `json:"clientLoss"`
		Clients    []clientSite `json:"clients"`
		Window     *[4]float64  `json:"window"` // only this part of the map
		Step       float64      `json:"step"`   // m between places; 0 = as in the usual map
		Paint      paint        `json:"paint"`  // the colours of a picture
	} `json:"cover"`
}

// sectorSite is one sector of a plan.
type sectorSite struct {
	Name         string   `json:"name"`
	Site         position `json:"site"`
	Height       float64  `json:"height"` // m above ground
	Radius       float64  `json:"radius"` // m
	GHz          float64  `json:"ghz"`
	Polarization string   `json:"polarization"`
	MHz          float64  `json:"mhz"`
	SNR          float64  `json:"snr"` // dB
	Sector       sector   `json:"sector"`
	Gain         float64  `json:"gain"`  // dBi
	Power        float64  `json:"power"` // dBm
	Loss         float64  `json:"loss"`  // dB
}

const mostSectors = 100 // in a file
type clientSite struct {
	Name   string   `json:"name"`
	At     position `json:"at"`
	Height float64  `json:"height"` // m above ground
	Gain   float64  `json:"gain"`   // dBi
	Power  float64  `json:"power"`  // dBm
	Loss   float64  `json:"loss"`   // dB
}

// exportResult tells the browser where it can get the file, one time.
type exportResult struct {
	URL  string `json:"url"`
	Name string `json:"name"`
	Size int    `json:"size"`
}

func exportName(id int) string { return fmt.Sprint("export ", id) }

// export makes a file while the user goes on with the map.
func (q *session) export(ctx, session context.Context, r request) {
	a := answer{ID: r.ID}
	var p exportQuery
	err := json.Unmarshal(r.Params, &p)
	var f file
	if err == nil {
		f, err = q.exportFile(ctx, r.ID, p)
	}
	if ctx.Err() != nil && session.Err() == nil {
		err = errors.New("canceled")
	}
	q.end(exportName(r.ID)) // before the answer, because then the browser can use the number again
	if err != nil {
		q.s.failed("export", err)
		a.Error = err.Error()
	} else {
		a.Result = exportResult{q.s.offer(f), f.name, len(f.data)}
	}
	q.reply(session, a)
}

// offer keeps a file until the browser gets it, but not longer than some minutes.
func (s *Server) offer(f file) string {
	url := "/files/" + rand.Text()
	s.offers.Store(url, f)
	time.AfterFunc(5*time.Minute, func() { s.offers.Delete(url) })
	return url
}

// deliver sends a file that an export made.
func (s *Server) deliver(w http.ResponseWriter, r *http.Request) {
	v, ok := s.offers.LoadAndDelete(r.URL.Path)
	if !ok {
		http.Error(w, "the file is not here any more; export it again", http.StatusNotFound)
		return
	}
	f := v.(file)
	w.Header().Set("Content-Type", f.kind)
	w.Header().Set("Content-Disposition", `attachment; filename="`+f.name+`"`)
	w.Header().Set("Content-Length", strconv.Itoa(len(f.data)))
	w.Header().Set("Cache-Control", "no-store")
	w.Write(f.data)
}

type file struct {
	name, kind string
	data       []byte
}

func (q *session) exportFile(ctx context.Context, id int, p exportQuery) (file, error) {
	s := q.s
	// One file at a time for each user, so nobody fills the queue.
	mine, err := q.turn(ctx, id, q.files)
	if err != nil {
		return file{}, err
	}
	defer mine()
	switch {
	case p.Link != nil:
		done, err := q.turn(ctx, id, s.room)
		if err != nil {
			return file{}, err
		}
		defer done()
		v, c, err := s.evaluate(ctx, *p.Link)
		if err != nil {
			return file{}, err
		}
		defer c.Close()
		switch p.Format {
		case "kml":
			return linkKML(*p.Link, v)
		case "csv":
			return linkCSV(c, p.Link.GHz, v)
		case "geojson":
			return linkGeoJSON(*p.Link, v)
		}
	case p.Cover != nil:
		switch p.Format {
		case "kmz", "tif", "png", "csv":
		default:
			return file{}, fmt.Errorf("unknown format %q", p.Format)
		}
		g, err := q.coverGrid(ctx, id, p)
		if err != nil {
			return file{}, err
		}
		switch p.Format {
		case "kmz":
			return g.kmz(p)
		case "tif":
			return file{"coverage.tif", "image/tiff", g.tiff()}, nil
		case "png":
			return g.picture()
		case "csv":
			return g.csv()
		}
	}
	return file{}, fmt.Errorf("unknown format %q", p.Format)
}

// coverGrid is the power at the clients, in dBm, from the sector with the largest margin. A picture with a smooth scale has the
// sector with the largest value of this scale. NaN = outside the circles or no data.
type coverGrid struct {
	w, h      int
	west, top float64 // the first point
	step      float64
	v         []float32
	best      []uint8   // the sector of each place
	need      []float64 // for each sector: dBm at the client, for the weaker direction
	base      []float64 // for each sector: the power minus this is the value that selects the best sector
	paint     *paint    // the scale of a picture; nil = the classes of the margin
	names     []string  // of the sectors
}

// value returns the value of a place on the scale.
func (g *coverGrid) value(i int) float64 { return float64(g.v[i]) - g.base[g.best[i]] }

// margin returns the margin of a place in dB.
func (g *coverGrid) margin(i int) float64 { return float64(g.v[i]) - g.need[g.best[i]] }

// coverGrid calculates the places of all sectors. Sectors with the same site, height, radius and frequency use the same path loss.
func (q *session) coverGrid(ctx context.Context, id int, p exportQuery) (*coverGrid, error) {
	c := p.Cover
	if len(c.Sectors) == 0 || len(c.Sectors) > mostSectors {
		return nil, fmt.Errorf("the plan must have 1 to %d sectors", mostSectors)
	}
	most := float64(mostExport)
	if p.Format == "csv" {
		most = mostRows // larger cells
	}
	if c.Step == 0 {
		for _, x := range c.Sectors {
			c.Step = math.Max(c.Step, math.Max(1, math.Round(x.Radius/coverPoints)))
		}
	}
	type group struct {
		query  coverQuery
		bounds ridgeline.Bounds
		list   []int // sectors
	}
	g := &coverGrid{step: c.Step}
	if err := c.Paint.check(); err != nil {
		return nil, err
	}
	if c.Paint.smooth() && (p.Format == "png" || p.Format == "kmz") {
		g.paint = &c.Paint
	}
	var groups []*group
	var all ridgeline.Bounds
	places := 0.
	for i, x := range c.Sectors {
		if err := x.Sector.check(); err != nil {
			return nil, err
		}
		threshold, err := q.s.threshold(c.coverQuery, x)
		if err != nil {
			return nil, err
		}
		g.need = append(g.need, threshold+math.Max(0, x.Power-c.ClientDBm))
		base := g.need[i]
		if g.paint != nil && g.paint.Mode == "signal" {
			base = 0
		} else if g.paint != nil && g.paint.Mode == "snr" {
			base = threshold - x.SNR
		}
		g.base = append(g.base, base)
		g.names = append(g.names, x.Name)
		k := c.coverQuery
		k.Site, k.Height, k.Radius, k.GHz, k.Polarization = x.Site, x.Height, x.Radius, x.GHz, x.Polarization
		if at := slices.IndexFunc(groups, func(o *group) bool { return o.query == k }); at >= 0 {
			groups[at].list = append(groups[at].list, i)
			continue
		}
		b := ridgeline.Bounds{MinE: x.Site[0] - x.Radius, MinN: x.Site[1] - x.Radius, MaxE: x.Site[0] + x.Radius, MaxN: x.Site[1] + x.Radius}
		if w := c.Window; w != nil {
			b = ridgeline.Bounds{MinE: math.Max(b.MinE, w[0]), MinN: math.Max(b.MinN, w[1]), MaxE: math.Min(b.MaxE, w[2]), MaxN: math.Min(b.MaxN, w[3])}
			if !(b.MaxE-b.MinE > c.Step && b.MaxN-b.MinN > c.Step) {
				continue // not in this part of the map
			}
		}
		if all = b.Union(all); len(groups) == 0 {
			all = b
		}
		places += (b.MaxE - b.MinE) * (b.MaxN - b.MinN)
		groups = append(groups, &group{k, b, []int{i}})
	}
	if len(groups) == 0 {
		return nil, errors.New("no sector reaches this part of the map")
	}
	// All circles together can need more work than the picture, and the picture can be larger than all circles.
	if area := math.Max(places, (all.MaxE-all.MinE)*(all.MaxN-all.MinN)); area/(c.Step*c.Step) > most {
		return nil, fmt.Errorf("too many places for this format; the smallest resolution for this area is %.1f m", math.Ceil(10*math.Sqrt(area/most))/10)
	}
	done := 0.
	for i, x := range groups {
		size := (x.bounds.MaxE - x.bounds.MinE) * (x.bounds.MaxN - x.bounds.MinN)
		loss, err := q.lossFor(ctx, id, detailQuery{coverQuery: x.query, Step: c.Step}, c.Window, most, func(v float64) { q.progress(id, (done+v*size)/places) })
		if err != nil {
			return nil, err
		}
		if done += size; i == 0 {
			// The places are a number of steps from the first site.
			k := x.query.Site
			west, east := int(math.Ceil((all.MinE-k[0])/g.step-1e-6)), int(math.Floor((all.MaxE-k[0])/g.step+1e-6))
			south, north := int(math.Ceil((all.MinN-k[1])/g.step-1e-6)), int(math.Floor((all.MaxN-k[1])/g.step+1e-6))
			g.w, g.h = east-west+1, north-south+1
			g.west, g.top = loss.west+float64(west-loss.east)*g.step, loss.top+float64(north-loss.north)*g.step
			g.v, g.best = make([]float32, g.w*g.h), make([]uint8, g.w*g.h)
			for i := range g.v {
				g.v[i] = float32(math.NaN())
			}
		}
		for _, i := range x.list {
			s := c.Sectors[i]
			g.join(loss, i, s, s.Power+c.ClientDB-s.Loss-c.ClientLoss)
		}
	}
	return g, nil
}

// threshold returns the lowest useful power at the receivers of a sector, in dBm.
func (s *Server) threshold(p coverQuery, x sectorSite) (float64, error) {
	if err := errors.Join(limit{"bandwidth", x.MHz, .0001, 10000}.check(), limit{"signal-to-noise ratio", x.SNR, -30, 60}.check()); err != nil {
		return 0, err
	}
	r, err := s.radio(x.GHz, x.Polarization, p.Noise, p.Model, p.Time, p.Trees)
	r.MHz, r.SNR = x.MHz, x.SNR
	return r.Sensitivity(), err
}

// join adds a sector: a place gets its values if its margin is larger.
func (g *coverGrid) join(loss *lossGrid, sector int, s sectorSite, budget float64) {
	a := s.Sector.mounted(s.Gain)
	first, last := max(0, int(math.Floor((g.top-loss.top)/g.step))), min(g.h-1, int(math.Ceil((g.top-loss.top)/g.step))+loss.h)
	left, right := max(0, int(math.Floor((loss.west-g.west)/g.step))), min(g.w-1, int(math.Ceil((loss.west-g.west)/g.step))+loss.w)
	var wg sync.WaitGroup
	workers := max(1, runtime.GOMAXPROCS(0)*3/4)
	for w := range workers {
		wg.Go(func() {
			for j := first + w; j <= last; j += workers {
				n := g.top - float64(j)*g.step
				for i := left; i <= right; i++ {
					e := g.west + float64(i)*g.step
					v, angle, ok := loss.at(e, n)
					if !ok {
						continue
					}
					v += budget + a.Gain(math.Atan2(e-s.Site[0], n-s.Site[1])*180/math.Pi-s.Sector.Azimuth, angle)
					if k := j*g.w + i; math.IsNaN(float64(g.v[k])) || v-g.base[sector] > g.value(k) {
						g.v[k], g.best[k] = float32(v), uint8(sector)
					}
				}
			}
		})
	}
	wg.Wait()
}

// at mixes the values of the four nearest places, as the browser does.
func (g *lossGrid) at(e, n float64) (received, angle float64, ok bool) {
	x, y := (e-g.west)/g.step, (g.top-n)/g.step
	i, j := math.Floor(x+1e-6), math.Floor(y+1e-6)
	fx, fy := math.Max(0, x-i), math.Max(0, y-j)
	if fx < 2e-6 {
		fx = 0
	}
	if fy < 2e-6 {
		fy = 0
	}
	sum := 0.
	for k, w := range [4]float64{(1 - fx) * (1 - fy), fx * (1 - fy), (1 - fx) * fy, fx * fy} {
		p, q := int(i)+k&1, int(j)+k>>1
		if w == 0 || p < 0 || q < 0 || p >= g.w || q >= g.h {
			continue
		}
		if v := float64(g.received[q*g.w+p]); !math.IsNaN(v) {
			received, angle, sum = received+w*v, angle+w*float64(g.angle[q*g.w+p]), sum+w
		}
	}
	return received / sum, angle / sum, sum >= .5
}

// lossFor calculates the path loss for a file. It has the resolution that the user selected, and more exact profiles than the
// maps on the screen.
func (q *session) lossFor(ctx context.Context, id int, p detailQuery, window *[4]float64, most float64, progress func(float64)) (*lossGrid, error) {
	s := q.s
	tx, radio, area, err := s.prepare(p.coverQuery)
	if err != nil {
		return nil, err
	}
	if p.Step == 0 {
		p.Step = area.Step
	}
	if !(p.Step >= 1 && p.Step <= area.Radius) {
		return nil, errors.New("the resolution must be 1 m or more, and not more than the radius")
	}
	p.Window = [4]float64{area.Center.E - area.Radius, area.Center.N - area.Radius, area.Center.E + area.Radius, area.Center.N + area.Radius}
	if window != nil {
		p.Window = *window
	}
	w, h, err := p.limit(&area)
	if err != nil {
		return nil, err
	}
	if w*h/(p.Step*p.Step) > most {
		return nil, fmt.Errorf("too many places for this format; the smallest resolution for this area is %.1f m", math.Ceil(10*math.Sqrt(w*h/most))/10)
	}
	area.Step, area.Samples, area.Relief = p.Step, fileSamples, nil // a file has the exact profiles
	key := s.lossKey(p.coverQuery)
	seen := s.losses.get(key)
	if seen.has(area) {
		return seen, nil
	}
	done, err := q.turn(ctx, id, s.exports)
	if err != nil {
		return nil, err
	}
	defer done()
	area.Workers = max(1, runtime.GOMAXPROCS(0)*3/4) // the other processors stay free for the map
	area.Known = seen.known(area)
	g := &lossGrid{step: area.Step, samples: area.Samples}
	last := time.Now()
	for row, err := range link.Cover(ctx, s.st, tx, radio, area) {
		if err != nil {
			return nil, err
		}
		if g.add(row); time.Since(last) > 200*time.Millisecond {
			progress(float64(row.Index+1) / float64(row.Rows))
			last = time.Now()
		}
	}
	s.losses.put(key, g)
	time.AfterFunc(10*time.Minute, func() { s.losses.drop(g) }) // it can be large
	return g, nil
}

// coverColors are the classes of the margin. The map in the browser has the same colours.
var coverColors = []struct {
	from float64 // dB
	name string
	c    color.NRGBA
}{{20, "20 dB or more", color.NRGBA{0x5b, 0x2a, 0x86, 170}}, {10, "10 to 20 dB", color.NRGBA{0xd0, 0x41, 0x7e, 160}}, {0, "0 to 10 dB", color.NRGBA{0xf7, 0xa5, 0x41, 160}}}

// class returns the colour index of a place in the palette.
func (g *coverGrid) class(place int) uint8 {
	if g.paint != nil {
		return g.paint.index(g.value(place))
	}
	for i, l := range coverColors {
		if g.margin(place) >= l.from {
			return uint8(i + 1)
		}
	}
	return 0 // also for NaN
}

func (g *coverGrid) palette() color.Palette {
	if g.paint != nil {
		return g.paint.palette()
	}
	p := color.Palette{color.NRGBA{}}
	for _, l := range coverColors {
		p = append(p, l.c)
	}
	return p
}

func pack(files ...file) ([]byte, error) {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, f := range files {
		w, err := z.Create(f.name)
		if err != nil {
			return nil, err
		}
		if _, err := w.Write(f.data); err != nil {
			return nil, err
		}
	}
	err := z.Close()
	return b.Bytes(), err
}

const projection = `PROJCS["ETRF2000-PL / CS92",GEOGCS["ETRF2000-PL",DATUM["D_ETRF2000_Poland",SPHEROID["GRS_1980",6378137.0,298.257222101]],PRIMEM["Greenwich",0.0],UNIT["Degree",0.0174532925199433]],PROJECTION["Transverse_Mercator"],PARAMETER["False_Easting",500000.0],PARAMETER["False_Northing",-5300000.0],PARAMETER["Central_Meridian",19.0],PARAMETER["Scale_Factor",0.9993],PARAMETER["Latitude_Of_Origin",0.0],UNIT["Meter",1.0]]`

// picture makes an image with a world file, so map programs know its place.
func (g *coverGrid) picture() (file, error) {
	m := image.NewPaletted(image.Rect(0, 0, g.w, g.h), g.palette())
	for i := range g.v {
		m.Pix[i] = g.class(i)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, m); err != nil {
		return file{}, err
	}
	world := fmt.Sprintf("%g\n0\n0\n%g\n%.2f\n%.2f\n", g.step, -g.step, g.west, g.top)
	z, err := pack(file{name: "coverage.png", data: b.Bytes()}, file{name: "coverage.pgw", data: []byte(world)}, file{name: "coverage.prj", data: []byte(projection)})
	return file{"coverage-png.zip", "application/zip", z}, err
}

func (g *coverGrid) csv() (file, error) {
	var b bytes.Buffer
	b.WriteString("latitude,longitude,received_dbm,margin_db,sector\n")
	names := make([]string, len(g.names))
	for i, n := range g.names {
		names[i] = strconv.Itoa(i + 1)
		if n != "" {
			names[i] = `"` + strings.ReplaceAll(n, `"`, `""`) + `"`
		}
	}
	for i, v := range g.v {
		if v != v {
			continue
		}
		lat, lon := ridgeline.Point{E: g.west + float64(i%g.w)*g.step, N: g.top - float64(i/g.w)*g.step}.LatLon()
		fmt.Fprintf(&b, "%.6f,%.6f,%.1f,%.1f,%s\n", lat, lon, v, g.margin(i), names[g.best[i]])
	}
	return file{"coverage.csv", "text/csv; charset=utf-8", b.Bytes()}, nil
}

func text(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func placemark(name string, p ridgeline.Point, extra string) string {
	lat, lon := p.LatLon()
	return fmt.Sprintf("<Placemark><name>%s</name>%s<Point><coordinates>%.7f,%.7f</coordinates></Point></Placemark>\n", text(name), extra, lon, lat)
}

const kmlStart = `<?xml version="1.0" encoding="UTF-8"?>
<kml xmlns="http://www.opengis.net/kml/2.2"><Document>
`

// kmz makes an overlay for Google Earth and for other programs that read KML. These programs need an image in geographic
// coordinates, so this one is calculated again.
func (g *coverGrid) kmz(q exportQuery) (file, error) {
	width, height := float64(g.w-1)*g.step, float64(g.h-1)*g.step
	low, high := [2]float64{90, 180}, [2]float64{-90, -180}
	for i := range 4 * 16 { // the edge of the square is a curve in degrees
		x, y := float64(i%16)/16*width, float64(i%16)/16*height
		p := [4]ridgeline.Point{{E: g.west + x, N: g.top}, {E: g.west + width, N: g.top - y}, {E: g.west + width - x, N: g.top - height}, {E: g.west, N: g.top - height + y}}[i/16]
		lat, lon := p.LatLon()
		for k, v := range [2]float64{lat, lon} {
			low[k], high[k] = math.Min(low[k], v), math.Max(high[k], v)
		}
	}
	nx, ny := g.w*3/2, g.h*3/2
	m := image.NewPaletted(image.Rect(0, 0, nx, ny), g.palette())
	for y := range ny {
		for x := range nx {
			p := ridgeline.FromLatLon(high[0]-(float64(y)+.5)/float64(ny)*(high[0]-low[0]), low[1]+(float64(x)+.5)/float64(nx)*(high[1]-low[1]))
			i, j := int(math.Round((p.E-g.west)/g.step)), int(math.Round((g.top-p.N)/g.step))
			if i >= 0 && j >= 0 && i < g.w && j < g.h {
				m.Pix[y*m.Stride+x] = g.class(j*g.w + i)
			}
		}
	}
	var pic bytes.Buffer
	if err := png.Encode(&pic, m); err != nil {
		return file{}, err
	}
	c := q.Cover
	var b strings.Builder
	b.WriteString(kmlStart + "<name>Coverage</name>\n")
	legend, title := "", "Margin"
	if g.paint == nil {
		for _, l := range coverColors {
			legend += fmt.Sprintf(`<font color="#%02x%02x%02x">&#9632;</font> margin %s<br/>`, l.c.R, l.c.G, l.c.B, l.name)
		}
	} else {
		unit := "dB"
		if title = map[string]string{"signal": "Signal", "snr": "Signal to noise", "margin": "Margin"}[g.paint.Mode]; g.paint.Mode == "signal" {
			unit = "dBm"
		}
		for _, s := range slices.Backward(g.paint.Stops) {
			legend += fmt.Sprintf(`<font color="%s">&#9632;</font> %g %s<br/>`, s.Color, s.At, unit)
		}
	}
	fmt.Fprintf(&b, "<GroundOverlay><name>"+title+"</name><description><![CDATA[%s]]></description><Icon><href>coverage.png</href></Icon><LatLonBox><north>%.8f</north><south>%.8f</south><east>%.8f</east><west>%.8f</west></LatLonBox></GroundOverlay>\n", legend, high[0], low[0], high[1], low[1])
	for i, x := range c.Sectors {
		p, err := x.Site.point()
		if err != nil {
			return file{}, err
		}
		b.WriteString(placemark(cmp.Or(x.Name, fmt.Sprint("Sector ", i+1)), p, fmt.Sprintf("<description>%s</description>", text(fmt.Sprintf("%g GHz, %g dBm, %s %g dBi, azimuth %g°, tilt %g°, skew %g°, height %g m", x.GHz, x.Power, x.Sector.Name, x.Gain, x.Sector.Azimuth, x.Sector.Tilt, x.Sector.Skew, x.Height)))))
	}
	for _, x := range c.Clients {
		p, err := x.At.point()
		if err != nil {
			return file{}, err
		}
		b.WriteString(placemark(x.Name, p, fmt.Sprintf("<description>height %g m, %g dBi, %g dBm, cable loss %g dB</description>", x.Height, x.Gain, x.Power, x.Loss)))
	}
	b.WriteString("</Document></kml>\n")
	z, err := pack(file{name: "doc.kml", data: []byte(b.String())}, file{name: "coverage.png", data: pic.Bytes()})
	return file{"coverage.kmz", "application/vnd.google-earth.kmz", z}, err
}

// tiff makes a GeoTIFF with the received power as 32-bit floats in EPSG:2180. Places without a value are NaN.
func (g *coverGrid) tiff() []byte {
	le := binary.LittleEndian
	type entry struct {
		id, kind uint16
		n        int
		v        []byte
	}
	num := func(size int, v ...int) (b []byte) {
		for _, x := range v {
			b = append(b, le.AppendUint32(nil, uint32(x))[:size]...)
		}
		return
	}
	double := func(v ...float64) (b []byte) {
		for _, x := range v {
			b = le.AppendUint64(b, math.Float64bits(x))
		}
		return
	}
	const short, long, ascii, real = 3, 4, 2, 12
	keys := num(2, 1, 1, 0, 3, 1024, 0, 1, 1, 1025, 0, 1, 1, 3072, 0, 1, 2180) // projected, pixel is area
	e := []entry{{256, long, 1, num(4, g.w)}, {257, long, 1, num(4, g.h)}, {258, short, 1, num(2, 32)}, {259, short, 1, num(2, 1)}, {262, short, 1, num(2, 1)}, {273, long, 1, nil}, {277, short, 1, num(2, 1)}, {278, long, 1, num(4, g.h)}, {279, long, 1, num(4, 4*len(g.v))}, {339, short, 1, num(2, 3)},
		{33550, real, 3, double(g.step, g.step, 0)}, {33922, real, 6, double(0, 0, 0, g.west-g.step/2, g.top+g.step/2, 0)}, {34735, short, len(keys) / 2, keys}, {42113, ascii, 4, []byte("nan\x00")}}
	at := 8 + 2 + 12*len(e) + 4
	data := at
	for _, x := range e {
		if len(x.v) > 4 {
			data += len(x.v)
		}
	}
	o := append([]byte("II*\x00"), num(4, 8)...)
	o = le.AppendUint16(o, uint16(len(e)))
	var extra []byte
	for _, x := range e {
		o = le.AppendUint32(le.AppendUint16(le.AppendUint16(o, x.id), x.kind), uint32(x.n))
		switch {
		case x.id == 273:
			o = append(o, num(4, data)...)
		case len(x.v) > 4:
			o = append(o, num(4, at+len(extra))...)
			extra = append(extra, x.v...)
		default:
			o = append(append(o, x.v...), make([]byte, 4-len(x.v))...)
		}
	}
	o = append(append(o, 0, 0, 0, 0), extra...)
	for _, v := range g.v {
		o = le.AppendUint32(o, math.Float32bits(v))
	}
	return o
}

func summary(q linkQuery, v *link.Result) string {
	return fmt.Sprintf("%.3f km, %g GHz, received %.1f dBm at B and %.1f dBm at A, margin %.1f dB, available %.4f %%", v.Distance, q.GHz, v.AB.Received, v.BA.Received, math.Min(v.AB.Margin, v.BA.Margin), v.Availability)
}

func stationText(q station, azimuth, tilt float64) string {
	return fmt.Sprintf("<description>antenna %g m above ground, azimuth %.1f°, tilt %.2f°, %g dBi, %g dBm, cable loss %g dB</description>", q.Height, azimuth, tilt, q.Gain, q.Power, q.Loss)
}

func linkKML(q linkQuery, v *link.Result) (file, error) {
	a, b := ridgeline.Point{E: q.A.At[0], N: q.A.At[1]}, ridgeline.Point{E: q.B.At[0], N: q.B.At[1]}
	la, oa := a.LatLon()
	lb, ob := b.LatLon()
	var o strings.Builder
	o.WriteString(kmlStart + "<name>Link</name>\n")
	o.WriteString(placemark("A", a, stationText(q.A, v.AzimuthAB, v.TiltAB)))
	o.WriteString(placemark("B", b, stationText(q.B, v.AzimuthBA, v.TiltBA)))
	fmt.Fprintf(&o, "<Placemark><name>Link</name><description>%s</description><Style><LineStyle><color>ff5b18c2</color><width>3</width></LineStyle></Style><LineString><altitudeMode>absolute</altitudeMode><coordinates>%.7f,%.7f,%.1f %.7f,%.7f,%.1f</coordinates></LineString></Placemark>\n</Document></kml>\n", text(summary(q, v)), oa, la, v.HeightA, ob, lb, v.HeightB)
	return file{"link.kml", "application/vnd.google-earth.kml+xml", []byte(o.String())}, nil
}

func linkGeoJSON(q linkQuery, v *link.Result) (file, error) {
	at := func(p position) []float64 {
		lat, lon := ridgeline.Point{E: p[0], N: p[1]}.LatLon()
		return []float64{round(lon, 7), round(lat, 7)}
	}
	type m = map[string]any
	site := func(name string, q station, received, az, tilt float64) m {
		return m{"type": "Feature", "geometry": m{"type": "Point", "coordinates": at(q.At)}, "properties": m{"name": name, "height_m": q.Height, "gain_dbi": q.Gain, "power_dbm": q.Power, "cable_loss_db": q.Loss, "received_dbm": round(received, 2), "azimuth_deg": round(az, 2), "tilt_deg": round(tilt, 3)}}
	}
	b, err := json.MarshalIndent(m{"type": "FeatureCollection", "features": []m{
		site("A", q.A, v.BA.Received, v.AzimuthAB, v.TiltAB), site("B", q.B, v.AB.Received, v.AzimuthBA, v.TiltBA),
		{"type": "Feature", "geometry": m{"type": "LineString", "coordinates": [][]float64{at(q.A.At), at(q.B.At)}}, "properties": m{
			"name": "Link", "distance_km": round(v.Distance, 4), "frequency_ghz": q.GHz, "threshold_dbm": round(v.AB.Threshold, 2),
			"margin_db": round(math.Min(v.AB.Margin, v.BA.Margin), 2), "path_loss_db": round(v.Loss.Total(), 2), "fresnel_free": round(v.Clearance, 3), "availability_percent": round(v.Availability, 6),
		}},
	}}, "", "  ")
	return file{"link.geojson", "application/geo+json", b}, err
}

// linkCSV writes the profile. The line and the zone include the curve of the Earth, so a program can draw them over the terrain.
func linkCSV(c *ridgeline.Cursor, ghz float64, v *link.Result) (file, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	w.Write([]string{"distance_m", "latitude", "longitude", "ground_m", "object_m", "land_cover", "line_m", "fresnel_radius_m"})
	d := v.Distance * 1000
	n := len(v.Profile) - 1
	step := max(1, n/5000)
	for i := 0; i <= n; i += step {
		if n-i < step {
			i = n
		}
		s := v.Profile[i]
		lat, lon := s.LatLon()
		row := []string{fmt.Sprintf("%.1f", s.Dist), fmt.Sprintf("%.7f", lat), fmt.Sprintf("%.7f", lon), "", "", ""}
		if s.HasData() {
			row[3], row[4] = fmt.Sprintf("%.2f", s.Terrain), fmt.Sprintf("%.1f", s.Object)
			class, err := c.BandAt(ridgeline.LandCover, s.Point)
			if err == nil {
				row[5] = ridgeline.Class(class).String()
			} else if !errors.Is(err, ridgeline.ErrNoData) {
				return file{}, err
			}
		}
		line := v.HeightA + (v.HeightB-v.HeightA)*s.Dist/d - s.Dist*(d-s.Dist)/(2*v.Radius*1000)
		w.Write(append(row, fmt.Sprintf("%.2f", line), fmt.Sprintf("%.2f", ridgeline.FirstFresnel(s.Dist, d, ghz))))
	}
	w.Flush()
	return file{"link-profile.csv", "text/csv; charset=utf-8", b.Bytes()}, w.Error()
}
