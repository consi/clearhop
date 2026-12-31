package web

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"image/color"
	"image/png"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/consi/clearhop/area"
	"github.com/consi/clearhop/link"
	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/view"
)

// land has data in the west half: ground at 100 m with a wall of 40 m.
type land struct{}

func (land) Rows(_ context.Context, _, _ int, t, o []int32) error {
	for i := range t {
		t[i], o[i] = 10000, 0
		if i%ridgeline.TileSize == 5000 {
			o[i] = 4000
		}
	}
	return nil
}

var testTile = ridgeline.TileID{E: 30, N: 32}

func start(t *testing.T) (dir, address string) {
	t.Helper()
	dir = t.TempDir()
	const w = ridgeline.TileSize / 8
	src := make([]uint8, w*w)
	for i := range src {
		if i%w < w/2 {
			src[i] = 1
		}
	}
	d, _, err := ridgeline.EncodeTile(t.Context(), ridgeline.TileSpec{ID: testTile, Sources: []ridgeline.Source{{Kind: ridgeline.NoData}, {Kind: ridgeline.LidarEVRF, Year: 2025, StepCM: 100, SigmaTerrain: 3, SigmaSurface: 3}}, CellSource: src}, land{})
	if err != nil {
		t.Fatal(err)
	}
	c := ridgeline.Climate{North: 55, West: 14, Step: 11, W: 2, H: 2}
	for name, v := range map[string]float64{"rain001": 27, "dn65": -163, "dn50": -39} {
		c.Fields = append(c.Fields, ridgeline.Field{Name: name, Scale: 100, Values: []float64{v, v, v, v}})
	}
	b, err := c.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := ridgeline.WriteTile(dir, testTile, d); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ridgeline.ClimateFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := ridgeline.Open(dir, ridgeline.Options{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := New(st, Options{Report: t.Errorf})
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error)
	go func() { done <- s.Run(ctx, l) }()
	t.Cleanup(func() {
		stop()
		if err := <-done; err != nil {
			t.Error("server:", err)
		}
		st.Close()
	})
	return dir, l.Addr().String()
}

type client struct {
	*testing.T
	c *websocket.Conn
}

func connect(t *testing.T, address string) client {
	t.Helper()
	c, _, err := websocket.Dial(t.Context(), "ws://"+address+"/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.SetReadLimit(1 << 24)
	t.Cleanup(func() { c.CloseNow() })
	return client{t, c}
}

// wait reads messages until the function accepts one.
func (c client) wait(ok func(kind websocket.MessageType, b []byte) bool) {
	c.Helper()
	ctx, stop := context.WithTimeout(c.Context(), 3*time.Minute) // coverage is slow with the race detector
	defer stop()
	for {
		kind, b, err := c.c.Read(ctx)
		if err != nil {
			c.Fatal(err)
		}
		if kind == websocket.MessageBinary && b[0] == msgText {
			if b, err = io.ReadAll(flate.NewReader(bytes.NewReader(b[1:]))); err != nil {
				c.Fatal(err)
			}
			kind = websocket.MessageText
		}
		if ok(kind, b) {
			return
		}
	}
}
func (c client) state(ok func(stateEvent) bool) (e stateEvent) {
	c.Helper()
	c.wait(func(k websocket.MessageType, b []byte) bool {
		e = stateEvent{}
		return k == websocket.MessageText && json.Unmarshal(b, &e) == nil && e.Event == "state" && ok(e)
	})
	return
}
func (c client) call(method string, params, result any) string {
	c.Helper()
	p, _ := json.Marshal(params)
	q, _ := json.Marshal(request{ID: 7, Method: method, Params: p})
	if err := c.c.Write(c.Context(), websocket.MessageText, q); err != nil {
		c.Fatal(err)
	}
	var a struct {
		ID     int
		Result json.RawMessage
		Error  string
	}
	c.wait(func(k websocket.MessageType, b []byte) bool {
		return k == websocket.MessageText && !bytes.Contains(b, []byte(`"event"`)) && json.Unmarshal(b, &a) == nil && a.ID == 7
	})
	if a.Error == "" {
		if err := json.Unmarshal(a.Result, result); err != nil {
			c.Fatal(err)
		}
	}
	return a.Error
}

func ask(kind, planes byte, k view.Key) []byte {
	le := binary.LittleEndian
	return le.AppendUint16(le.AppendUint16([]byte{kind, planes, k.Level}, k.X), k.Y)
}

func TestServer(t *testing.T) {
	dir, address := start(t)
	c := connect(t, address)
	s := c.state(func(e stateEvent) bool { return e.Ready == 1 })
	b := testTile.Bounds()
	if s.Tiles != 1 || !s.Climate || s.Bounds == nil || *s.Bounds != [4]float64{b.MinE, b.MinN, b.MinE + 8191, b.MaxN} {
		t.Errorf("%+v %v", s, s.Bounds) // the area is the part with data, not the complete tile
	}

	k := view.Key{Level: 2, X: uint16(b.MinE/1024) + 4, Y: uint16(b.MinN / 1024)}
	c.c.Write(t.Context(), websocket.MessageBinary, ask(msgWant, 1|2, k))
	c.wait(func(kind websocket.MessageType, m []byte) bool {
		if kind != websocket.MessageBinary {
			return false
		}
		if m[0] != msgTiles || readItem(m[1:]) != (item{3, k}) || m[7] != 0 {
			t.Fatalf("% x", m[:8])
		}
		n, i := binary.Uvarint(m[8:])
		if n < 20 || len(m) < 8+i+int(n) {
			t.Error("the terrain has", n, "bytes")
		}
		return true
	})
	c.c.Write(t.Context(), websocket.MessageBinary, ask(msgWant, borderBit, view.Key{Level: 7, X: 3, Y: 3}))
	c.wait(func(kind websocket.MessageType, m []byte) bool {
		if kind != websocket.MessageBinary {
			return false
		}
		if m[0] != msgBorders || len(m) < 500 {
			t.Error("boundaries:", len(m), "bytes")
		}
		return true
	})

	var p pointResult
	if e := c.call("point", map[string]any{"at": []float64{b.MinE + 100, b.MinN + 100}}, &p); e != "" || p.Terrain == nil || math.Abs(*p.Terrain-100) > .2 || p.Survey == "" {
		t.Errorf("%s %+v", e, p)
	}
	p = pointResult{}
	if e := c.call("point", map[string]any{"at": []float64{b.MaxE - 100, b.MinN + 100}}, &p); e != "" || p.Terrain != nil {
		t.Errorf("a point without data: %s %+v", e, p)
	}
	var at position
	var forms []area.Form
	if e := c.call("forms", map[string]any{"at": []float64{500000, 500000}}, &forms); e != "" || len(forms) != 7 {
		t.Error(e, forms)
	}
	for _, f := range forms {
		if e := c.call("locate", map[string]any{"text": f.Text}, &at); e != "" || math.Hypot(at[0]-500000, at[1]-500000) > 20 {
			t.Error(f, e, at)
		}
	}
	if e := c.call("locate", map[string]any{"text": "52.0, 19.0"}, &at); e != "" || math.Abs(at[0]-500000) > 1 {
		t.Error(e, at)
	}
	q := linkQuery{A: station{position{b.MinE + 1000, b.MinN + 5000}, 20, 23, 20, 0}, B: station{position{b.MinE + 4000, b.MinN + 5000}, 20, 23, 20, 0}, GHz: 5.8, MHz: 40, SNR: 20}
	var r linkResult
	if e := c.call("link", q, &r); e != "" || r.Margin < 10 || r.Clearance < 1 || math.Abs(r.Distance-3) > .01 || len(r.Profile.At) != len(r.Profile.Kind) || len(r.Profile.At) > profilePoints+2 {
		t.Errorf("%s %+v", e, r)
	}
	free := r.Margin
	low := q
	low.GHz, low.Noise = .1, "quiet"
	var quietPlace, city linkResult
	e1 := c.call("link", low, &quietPlace)
	low.Noise = "city"
	if e2 := c.call("link", low, &city); e1+e2 != "" || city.Threshold < quietPlace.Threshold+10 {
		t.Error("the place has no effect on the noise at 100 MHz", e1, e2, city.Threshold, quietPlace.Threshold)
	}
	q.B.Power, q.B.Loss = 14, 2 // each direction has its own budget
	if e := c.call("link", q, &r); e != "" || math.Abs(free-r.Margin-8) > .01 || math.Abs(r.Received-r.Up-6) > .01 {
		t.Errorf("%s %+v", e, r)
	}
	q.B.At[0] = b.MinE + 7000 // behind the wall
	if e := c.call("link", q, &r); e != "" || r.Margin > free-10 || r.Clearance > 0 || math.Abs(r.Worst-4000) > 3 {
		t.Errorf("%s %+v", e, r)
	}
	for _, x := range []struct {
		change func(*linkQuery)
		want   string
	}{
		{func(q *linkQuery) { q.GHz = 200 }, "frequency"},
		{func(q *linkQuery) { q.A.Height = -1 }, "site A: height"},
		{func(q *linkQuery) { q.B.Gain = 99 }, "site B: antenna gain"},
		{func(q *linkQuery) { q.B.At = position{b.MaxE - 5, b.MinN + 5000} }, "no terrain data"},
		{func(q *linkQuery) { q.B.At = position{9e5, 9e5} }, "longer than"},
		{func(q *linkQuery) { q.B.At = position{-5, 0} }, "not in Poland"},
		{func(q *linkQuery) { q.Model = "x" }, "unknown model"},
		{func(q *linkQuery) { q.Model = "p2001" }, "time"},
	} {
		w := q
		x.change(&w)
		if e := c.call("link", w, &r); !strings.Contains(e, x.want) {
			t.Errorf("%q is not in %q", x.want, e)
		}
	}
	if e := c.call("format", nil, &r); !strings.Contains(e, "unknown method") {
		t.Error(e)
	}

	// the server finds a change of the data
	if err := os.Remove(testTile.Path(dir)); err != nil {
		t.Fatal(err)
	}
	if e := c.state(func(e stateEvent) bool { return e.Version != s.Version }); e.Tiles != 0 || e.Bounds != nil {
		t.Errorf("%+v", e)
	}

	// bad messages end the connection
	for _, m := range [][]byte{{}, {9}, {msgWant, 1, 2}, ask(msgWant, 0, k), ask(msgWant, 1, view.Key{Level: 40})} {
		x := connect(t, address)
		x.c.Write(t.Context(), websocket.MessageBinary, m)
		ctx, stop := context.WithTimeout(t.Context(), 5*time.Second)
		for err := error(nil); err == nil; {
			_, _, err = x.c.Read(ctx)
		}
		if ctx.Err() != nil {
			t.Errorf("no end of the connection after % x", m)
		}
		stop()
	}
	if _, _, err := websocket.Dial(t.Context(), "ws://"+address+"/ws", &websocket.DialOptions{HTTPHeader: http.Header{"Origin": {"https://example.org"}}}); err == nil {
		t.Error("a page of another site can connect")
	}
}

// coverMap is a map as the browser keeps it, and coverMaps has them with their number and pass.
type coverMap struct {
	west, north, step float64
	width, height     int
	rows              int
	data              []int
	copied            int // places from the base
}
type coverMaps map[[2]uint32]*coverMap

// read decodes the rows of a message.
func (l coverMaps) read(t *testing.T, m []byte) *coverMap {
	t.Helper()
	le := binary.LittleEndian
	f := func(i int) float64 { return math.Float64frombits(le.Uint64(m[6+8*i:])) }
	u := func(i int) int { return int(le.Uint16(m[62+2*i:])) }
	k := [2]uint32{le.Uint32(m[1:]), uint32(m[5])}
	o := l[k]
	if o == nil {
		o = &coverMap{west: f(0), north: f(1), step: f(2), width: u(0), height: u(1), data: make([]int, 2*u(0)*u(1))}
		l[k] = o
	}
	first, n := u(2), u(3)
	if o.rows != first {
		t.Fatal("the rows are not in sequence")
	}
	o.rows += n
	columns, lines := make([]int, o.width), make([]int, n) // of the base; -1 = not there
	var base *coverMap
	place := func(v float64, most int) int {
		if i := int(math.Round(v)); base != nil && math.Abs(v-float64(i)) < 1e-3 && i >= 0 && i < most {
			return i
		}
		return -1
	}
	if id := le.Uint32(m[70:]); id != 0 {
		if base = l[[2]uint32{id, uint32(m[74])}]; base == nil {
			t.Fatal("the browser does not have the base", id)
		}
		for x := range columns {
			columns[x] = place((o.west-base.west+float64(x)*o.step)/base.step, base.width)
		}
		for y := range lines {
			lines[y] = place((base.north-o.north+float64(first+y)*o.step)/base.step, base.rows)
		}
	}
	z, err := io.ReadAll(flate.NewReader(bytes.NewReader(m[75:])))
	if err != nil {
		t.Fatal(err)
	}
	if len(z)%4 != 0 {
		t.Fatal("not a complete number of values:", len(z))
	}
	places := len(z) / 4
	for k := range 2 {
		high := z[2*k*places:][:2*places]
		at := 0
		for y, j := range lines {
			last := 0
			for x, i := range columns {
				if base != nil && i >= 0 && j >= 0 {
					last = base.data[2*(j*base.width+i)+k]
					o.copied += k
				} else if at == places {
					t.Fatal("not enough values")
				} else {
					d := int(high[at])<<8 | int(high[places+at])
					last += d>>1 ^ -(d & 1)
					at++
				}
				o.data[2*((first+y)*o.width+x)+k] = last
			}
		}
		if at != places {
			t.Fatal("too many values:", places-at)
		}
	}
	return o
}

// angleOf is the opposite of angleCode.
func angleOf(v int) float64 {
	x := float64(v-angleZero) / angleMost
	return 90 * x * math.Abs(x)
}

func TestRadius(t *testing.T) {
	_, address := start(t)
	c := connect(t, address)
	b := testTile.Bounds()
	q := coverQuery{Site: position{b.MinE + 3000, b.MinN + 6000}, Height: 200, ClientHeight: 10, Radius: mostRadius, GHz: .145, Quick: true}
	var r coverResult
	if e := c.call("cover", q, &r); e != "" || r.Step != 8*mostRadius/coverPoints || !r.Rough {
		t.Error("a mast on a high mountain:", e, r)
	}
	// The smallest places are possible with each radius, because the part on the screen is small.
	for _, radius := range []float64{100, 1500, 20e3, 50e3, 100e3, mostRadius} {
		d := detailQuery{coverQuery: q, Step: 1, Window: [4]float64{b.MinE + 2950, b.MinN + 6000, b.MinE + 3050, b.MinN + 6060}}
		d.Radius = radius
		if e := c.call("detail", d, &r); e != "" || r.Step < 1 || r.Step >= 2 {
			t.Error("a detail map in a radius of", radius, e, r)
		}
	}
	q.Radius++
	if e := c.call("cover", q, &r); !strings.Contains(e, "250 km") {
		t.Error("a radius that is too large:", e)
	}
}

func TestHomes(t *testing.T) {
	_, address := start(t)
	c := connect(t, address)
	b := testTile.Bounds()
	circle := func(r float64) map[string]any {
		return map[string]any{"site": position{b.MinE + 6000, b.MinN + 6000}, "radius": r}
	}
	ask := func(circles ...map[string]any) (r homesResult, sum int) {
		t.Helper()
		for range 200 { // the overviews are not ready at once
			if e := c.call("homes", map[string]any{"circles": circles}, &r); e != "" {
				t.Fatal(e)
			}
			if r.Missing == 0 {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		z, err := io.ReadAll(flate.NewReader(bytes.NewReader(r.Cells)))
		if err != nil {
			t.Fatal(err)
		}
		for len(z) > 0 {
			_, k := binary.Uvarint(z)
			n, m := binary.Uvarint(z[k:])
			z, sum = z[k+m:], sum+int(n)
		}
		return
	}
	one, sum := ask(circle(5000))
	if one.Missing != 0 || one.Cell != 32 {
		t.Error(one.Missing, one.Cell)
	}
	if _, two := ask(circle(5000), circle(5000)); two != sum {
		t.Error("the same building counts two times:", two, sum)
	}
	if _, near := ask(circle(1000)); near > sum {
		t.Error("a small circle has more buildings:", near, sum)
	}
	if wide, all := ask(circle(100000)); wide.Cell != 512 || all < sum {
		t.Error("a large circle:", wide.Cell, all)
	}
	t.Log(sum, "buildings")
	if e := c.call("homes", map[string]any{}, &one); !strings.Contains(e, "1 to 100") {
		t.Error(e)
	}
}

func TestCut(t *testing.T) {
	var c cut
	old, _ := json.Marshal(bytes.Repeat([]byte{15}, 360))
	if err := json.Unmarshal(old, &c); err != nil || c[0] != 3 || len(c) != 360 {
		t.Error("a cut of an old version:", c, err)
	}
	c[7] = 12.34
	b, _ := json.Marshal(c)
	var o cut
	if err := json.Unmarshal(b, &o); err != nil || math.Abs(o[7]-12.34) > 1e-9 || math.Abs(o[8]-3) > 1e-9 {
		t.Error(o[7], o[8], err)
	}
	if err := json.Unmarshal([]byte(`"AAAA"`), &o); err == nil {
		t.Error("a cut with 3 values")
	}
}

func TestAngleCode(t *testing.T) {
	for el := -90.; el <= 90; el += .1 {
		if v := angleOf(angleCode(el)); math.Abs(v-el) > math.Max(.001, .019*math.Sqrt(math.Abs(el))) {
			t.Errorf("%.1f degrees are %.2f", el, v)
		}
	}
}

func TestSector(t *testing.T) {
	_, address := start(t)
	c := connect(t, address)
	b := testTile.Bounds()
	var list []antenna
	if e := c.call("antennas", map[string]any{}, &list); e != "" || len(list) != len(link.Typical()) || len(list[0].H) != 360 {
		t.Fatal(e, len(list))
	}
	a := list[1]
	if a.Width < 88 || a.Width > 92 {
		t.Error(a.Name, a.Width)
	}
	if e := c.call("antenna", map[string]any{"text": "hello"}, &a); !strings.Contains(e, "not an antenna file") {
		t.Error(e)
	}
	turned := sector{Azimuth: 200, Tilt: 3, Skew: 10, antenna: a}
	q := coverQuery{Site: position{b.MinE + 3000, b.MinN + 6000}, Height: 40, ClientHeight: 10, Radius: 2500, GHz: 5.8}
	p, _ := json.Marshal(q)
	r, _ := json.Marshal(request{ID: 9, Method: "cover", Params: p})
	c.c.Write(t.Context(), websocket.MessageText, r)

	// the browser gets three maps, and the last one has all rows
	le := binary.LittleEndian
	rows, passes, width := 0, map[byte]bool{}, 0
	var loss, angle []int
	var step, west, north, noise, free, gas, unit float64
	maps := coverMaps{}
	c.wait(func(kind websocket.MessageType, m []byte) bool {
		if kind == websocket.MessageText {
			var x answer
			json.Unmarshal(m, &x)
			if x.ID == 9 && x.Error != "" {
				t.Fatal(x.Error)
			}
			return x.ID == 9 && !bytes.Contains(m, []byte(`"event"`))
		}
		if m[0] != msgCover || le.Uint32(m[1:]) != 9 {
			t.Fatalf("% x", m[:8])
		}
		o := maps.read(t, m)
		if passes[m[5]] = true; m[5] != 2 {
			return false
		}
		f := func(i int) float64 { return math.Float64frombits(le.Uint64(m[6+8*i:])) }
		west, north, step, noise, free, gas, unit = f(0), f(1), f(2), f(3), f(4), f(5), f(6)
		width = int(le.Uint16(m[62:]))
		n := int(le.Uint16(m[68:]))
		if int(le.Uint16(m[66:])) != rows {
			t.Error("the rows are not in sequence")
		}
		rows += n
		for z := o.data[2*width*(rows-n) : 2*width*rows]; len(z) > 0; z = z[2:] {
			loss, angle = append(loss, z[0]), append(angle, z[1])
		}
		return false
	})
	if len(passes) != 3 || rows != width || step != 10 {
		t.Fatal(passes, rows, width, step)
	}

	// the map, the export and the complete calculation of a link give the same margin
	const power, gain, clientGain, clientPower, cable, mhz, snr = 23., 17., 20., 18., 1., 40., 20.
	threshold := noise + 10*math.Log10(mhz) + snr
	post := func(format string, body map[string]any) (string, []byte) {
		t.Helper()
		body["format"] = format
		var e exportResult
		if problem := c.call("export", body, &e); problem != "" {
			return problem, nil
		}
		r, err := http.Get("http://" + address + e.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		o, _ := io.ReadAll(r.Body)
		if len(o) != e.Size || !strings.Contains(r.Header.Get("Content-Disposition"), e.Name) || r.StatusCode != 200 {
			t.Error(format, len(o), e, r.Header)
		}
		if r, err := http.Get("http://" + address + e.URL); err != nil || r.StatusCode != http.StatusNotFound {
			t.Error("the file is there two times", err)
		}
		return "", o
	}
	cover := map[string]any{"cover": map[string]any{"clientHeight": q.ClientHeight, "sectors": []sectorSite{{Name: "North", Site: q.Site, Height: q.Height, Radius: q.Radius, GHz: q.GHz, MHz: mhz, SNR: snr, Sector: turned, Gain: gain, Power: power, Loss: cable}}, "clientGain": clientGain, "clientPower": clientPower, "clientLoss": cable,
		"clients": []clientSite{{Name: "Client <1>", At: position{b.MinE + 3500, b.MinN + 6500}, Height: 12, Gain: 23, Power: 18}}}}
	code, tif := post("tif", cover)
	if code != "" || string(tif[:4]) != "II*\x00" {
		t.Fatal(code, len(tif))
	}
	grid := tif[len(tif)-4*width*width:]
	mounted := turned.mounted(gain)
	most := 0.
	for _, at := range [][2]int{{300, 250}, {250, 400}, {120, 260}, {200, 420}, {255, 180}, {430, 300}, {449, 250}} {
		k := at[1]*width + at[0]
		x := position{west + float64(at[0])*step, north - float64(at[1])*step}
		var r linkResult
		l := linkQuery{A: station{q.Site, q.Height, gain, power, cable}, B: station{x, q.ClientHeight, clientGain, clientPower, cable}, GHz: q.GHz, MHz: mhz, SNR: snr, Sector: &turned}
		if e := c.call("link", l, &r); e != "" {
			t.Fatal(e)
		}
		fromFile := float64(math.Float32frombits(le.Uint32(grid[4*k:]))) - threshold - (power - clientPower)
		az := math.Atan2(x[0]-q.Site[0], x[1]-q.Site[1])*180/math.Pi - turned.Azimuth
		fromMap := clientPower - 2*cable + clientGain + mounted.Gain(az, angleOf(angle[k])) - (free + 20*math.Log10(r.Distance) + gas*r.Distance + excessStart + float64(loss[k]-1)*unit) - threshold
		most = math.Max(most, math.Max(math.Abs(fromFile-r.Margin), math.Abs(fromMap-r.Margin)))
		t.Logf("%.2f km: link %.2f dB, export %.2f dB, map %.2f dB", r.Distance, r.Margin, fromFile, fromMap)
	}
	if most > 1 {
		t.Errorf("the margins are up to %.2f dB different", most)
	}

	for format, want := range map[string][]string{"kmz": {"doc.kml", "coverage.png"}, "png": {"coverage.png", "coverage.pgw", "coverage.prj"}} {
		code, o := post(format, cover)
		z, err := zip.NewReader(bytes.NewReader(o), int64(len(o)))
		if code != "" || err != nil || len(z.File) != len(want) {
			t.Fatal(format, code, err)
		}
		for i, f := range z.File {
			r, _ := f.Open()
			x, _ := io.ReadAll(r)
			if f.Name != want[i] {
				t.Error(f.Name)
			}
			switch path.Ext(f.Name) {
			case ".png":
				if _, err := png.Decode(bytes.NewReader(x)); err != nil {
					t.Error(format, err)
				}
			case ".kml":
				checkXML(t, x)
			}
		}
	}
	if code, o := post("csv", cover); code != "" || bytes.Count(o, []byte("\n")) < 150000 {
		t.Error("CSV:", code, len(o))
	}
	l := map[string]any{"link": linkQuery{A: station{q.Site, 20, 23, 20, 0}, B: station{position{b.MinE + 4500, b.MinN + 5000}, 20, 23, 20, 0}, GHz: 5.8, MHz: 40, SNR: 20}}
	if code, o := post("kml", l); code != "" {
		t.Error("KML:", code)
	} else {
		checkXML(t, o)
	}
	if code, o := post("csv", l); code != "" || bytes.Count(o, []byte("\n")) < 1500 {
		t.Error("profile:", code, len(o))
	}
	if code, o := post("geojson", l); code != "" || !json.Valid(o) {
		t.Error("GeoJSON:", code)
	}
	if code, _ := post("doc", l); !strings.Contains(code, "unknown format") {
		t.Error("unknown format:", code)
	}
}

// A detail map has more places than the usual one, and a movement calculates only the new places.
func TestDetail(t *testing.T) {
	_, address := start(t)
	c := connect(t, address)
	b := testTile.Bounds()
	q := coverQuery{Site: position{b.MinE + 3000, b.MinN + 6000}, Height: 40, ClientHeight: 10, Radius: 5000, GHz: 5.8}
	id := 100
	maps := coverMaps{}
	detail := func(west float64) (width, height, places int, r coverResult) {
		t.Helper()
		id++
		p, _ := json.Marshal(detailQuery{q, [4]float64{west, b.MinN + 6000, west + 600, b.MinN + 6400}, 3})
		m, _ := json.Marshal(request{ID: id, Method: "detail", Params: p})
		c.c.Write(t.Context(), websocket.MessageText, m)
		c.wait(func(kind websocket.MessageType, m []byte) bool {
			if kind == websocket.MessageText {
				if strings.Contains(string(m), `"event"`) {
					return false
				}
				x := answer{Result: &r}
				json.Unmarshal(m, &x)
				if x.ID == id && x.Error != "" {
					t.Fatal(x.Error)
				}
				return x.ID == id
			}
			if m[0] == msgCover {
				if m[5] != passDetail {
					t.Error("pass", m[5])
				}
				le := binary.LittleEndian
				width, height = int(le.Uint16(m[62:])), int(le.Uint16(m[64:]))
				places += width * int(le.Uint16(m[68:]))
				maps.read(t, m)
			}
			return false
		})
		return
	}
	w, h, n, r := detail(b.MinE + 4000)
	if r.Step != 2.5 || w != 241 || h != 161 || n != w*h {
		t.Error(w, h, n, r)
	}
	if _, _, n, _ = detail(b.MinE + 4100); n != w*h {
		t.Error("the second map is not complete:", n)
	}

	// The browser had 201 of the 241 columns. The map must be the same as for a browser that has nothing.
	if m := maps[[2]uint32{uint32(id), passDetail}]; m.copied != 201*h {
		t.Error("copied places:", m.copied)
	}
	moved := maps[[2]uint32{uint32(id), passDetail}].data
	c, maps = connect(t, address), coverMaps{}
	detail(b.MinE + 4100)
	if m := maps[[2]uint32{uint32(id), passDetail}]; m.copied != 0 || !slices.Equal(m.data, moved) {
		t.Error("the map with copied places is different", m.copied)
	}

	// the export of this part has the same places, and its power agrees with the link
	var e exportResult
	problem := c.call("export", map[string]any{"format": "tif", "cover": map[string]any{"clientHeight": q.ClientHeight,
		"sectors": []sectorSite{{Site: q.Site, Height: q.Height, Radius: q.Radius, GHz: q.GHz, MHz: 20, SNR: 20, Sector: sector{antenna: typicalAntennas()[0]}}}, "window": [4]float64{b.MinE + 4100, b.MinN + 6000, b.MinE + 4700, b.MinN + 6400}, "step": 2.5}}, &e)
	if problem != "" || e.Size < 4*w*h || e.Size > 4*w*h+1000 {
		t.Error(problem, e.Size, 4*w*h)
	}

	wide := []sectorSite{{Site: q.Site, Height: 20, Radius: 5000, GHz: 6, MHz: 20, SNR: 20, Sector: sector{antenna: typicalAntennas()[0]}}}
	if e := c.call("export", map[string]any{"format": "csv", "cover": map[string]any{"clientHeight": 5, "step": 1, "sectors": wide}}, &e); !strings.Contains(e, "smallest resolution for this area is 4.5 m") {
		t.Error(e)
	}

	// an export can stop
	c.c.Write(t.Context(), websocket.MessageText, []byte(`{"id":900,"method":"export","params":{"format":"tif","cover":`+string(must(json.Marshal(map[string]any{"clientHeight": 5, "step": 5, "sectors": wide})))+`}}`))
	c.c.Write(t.Context(), websocket.MessageText, []byte(`{"id":901,"method":"cancel","params":900}`))
	c.wait(func(kind websocket.MessageType, m []byte) bool {
		var x answer
		json.Unmarshal(m, &x)
		if kind == websocket.MessageText && x.ID == 900 && !strings.Contains(string(m), `"event"`) {
			if x.Error != "canceled" {
				t.Error(string(m))
			}
			return true
		}
		return false
	})
	var g climateGrid
	if e := c.call("climate", nil, &g); e != "" || len(g.Fields) != 3 || g.Fields[0].Values[0] != 27 || math.Abs(g.Fields[1].Values[0]-1.331) > .001 {
		t.Error(e, len(g.Fields))
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func checkXML(t *testing.T, b []byte) {
	t.Helper()
	d := xml.NewDecoder(bytes.NewReader(b))
	for {
		if _, err := d.Token(); err == io.EOF {
			return
		} else if err != nil {
			t.Fatal(err)
		}
	}
}

func TestFiles(t *testing.T) {
	_, address := start(t)
	get := func(path, tag string) (*http.Response, []byte) {
		t.Helper()
		q, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+path, nil)
		q.Header.Set("If-None-Match", tag)
		r, err := http.DefaultClient.Do(q)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Fatal(err)
		}
		return r, b
	}
	r, b := get("/", "")
	if r.StatusCode != 200 || !bytes.Contains(b, []byte("/assets/index-")) || r.Header.Get("Content-Security-Policy") == "" {
		t.Error("the page is not complete; run npm run build in web/ui")
	}
	if r, _ := get("/", r.Header.Get("ETag")); r.StatusCode != http.StatusNotModified {
		t.Error(r.Status)
	}
	for _, p := range []string{"/nothing", "/../server.go", "/dist/index.html"} {
		if r, _ := get(p, ""); r.StatusCode != http.StatusNotFound {
			t.Error(p, r.Status)
		}
	}
	_, b = get("/places.json", "")
	var l []place
	if err := json.Unmarshal(b, &l); err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for _, p := range l {
		count[p.Kind]++
		if p.Name == "Gostynin" && p.Kind == "city" && (p.E < 529000 || p.E > 535000 || p.N < 503000 || p.N > 509000) {
			t.Error("Gostynin is at", p.E, p.N)
		}
	}
	if count["voivodeship"] != 16 || count["city"] < 1000 || count["county"] != 314 {
		t.Error(count)
	}
}

func TestClip(t *testing.T) {
	b := ridgeline.Bounds{MaxE: 10, MaxN: 10}
	p, q, ok := clip(ridgeline.Point{E: -5, N: 5}, ridgeline.Point{E: 15, N: 5}, b)
	if !ok || p.E != 0 || q.E != 10 {
		t.Error(p, q, ok)
	}
	if _, _, ok := clip(ridgeline.Point{E: -5, N: 5}, ridgeline.Point{E: 5, N: 25}, b); ok {
		t.Error("a line outside the box")
	}
}

// A file with many sectors has the best sector for each place.
func TestPlan(t *testing.T) {
	_, address := start(t)
	c := connect(t, address)
	b := testTile.Bounds()
	a := typicalAntennas()[1]
	mast, other := position{b.MinE + 3000, b.MinN + 6000}, position{b.MinE + 4207.3, b.MinN + 6411.9} // not a number of steps apart
	list := []sectorSite{
		{Name: "North", Site: mast, Height: 30, Radius: 1500, GHz: 5.8, Polarization: "v", MHz: 20, SNR: 20, Sector: sector{Azimuth: 0, Tilt: 2, antenna: a}, Gain: 17, Power: 23, Loss: 1},
		{Name: "South, \"low\"", Site: mast, Height: 30, Radius: 1500, GHz: 5.8, Polarization: "v", MHz: 20, SNR: 15, Sector: sector{Azimuth: 180, Tilt: 2, antenna: a}, Gain: 17, Power: 20, Loss: 1},
		{Name: "Other", Site: other, Height: 25, Radius: 1200, GHz: 2.4, Polarization: "h", MHz: 10, SNR: 20, Sector: sector{Azimuth: 270, Tilt: 2, antenna: a}, Gain: 15, Power: 23, Loss: 1},
	}
	const clientPower, clientGain = 20., 18.
	cover := map[string]any{"clientHeight": 8, "step": 25, "sectors": list, "clientGain": clientGain, "clientPower": clientPower}
	var e exportResult
	if p := c.call("export", map[string]any{"format": "csv", "cover": cover}, &e); p != "" {
		t.Fatal(p)
	}
	r, err := http.Get("http://" + address + e.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	rows, err := csv.NewReader(r.Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	seen, clear := map[string]int{}, 0
	for i := 1; i < len(rows); i += len(rows) / 60 {
		row := rows[i]
		f := func(k int) float64 { v, _ := strconv.ParseFloat(row[k], 64); return v }
		p := ridgeline.FromLatLon(f(0), f(1))
		at := position{math.Round((p.E-mast[0])/25)*25 + mast[0], math.Round((p.N-mast[1])/25)*25 + mast[1]}
		margins := map[string]float64{}
		best, second := math.Inf(-1), math.Inf(-1)
		for _, s := range list {
			if d := math.Hypot(at[0]-s.Site[0], at[1]-s.Site[1]); d > s.Radius || d < 30 {
				continue
			}
			var v linkResult
			q := linkQuery{A: station{s.Site, s.Height, s.Gain, s.Power, s.Loss}, B: station{at, 8, clientGain, clientPower, 0}, GHz: s.GHz, Polarization: s.Polarization, MHz: s.MHz, SNR: s.SNR, Sector: &s.Sector}
			if p := c.call("link", q, &v); p != "" {
				t.Fatal(p)
			}
			m := v.Margin
			margins[s.Name] = m
			if m > best {
				best, second = m, best
			} else {
				second = math.Max(second, m)
			}
		}
		if len(margins) == 0 {
			continue
		}
		seen[row[4]]++
		m, ok := margins[row[4]]
		if !ok {
			t.Errorf("%v has the sector %q, which does not reach it", at, row[4])
		}
		if best-second > 8 {
			clear++
			if m != best {
				t.Errorf("%v has the sector %q, not the best one: %v", at, row[4], margins)
			}
		}
		// the places of the other mast are mixed from four places
		if row[4] != "Other" && math.Abs(m-f(3)) > 1 {
			t.Errorf("%v: the margin of the link is %.1f dB, in the file %.1f dB", at, m, f(3))
		}
	}
	if len(seen) != 3 || clear < 15 {
		t.Error("the places are not varied enough:", seen, clear)
	}
	cover["sectors"] = []sectorSite{}
	if p := c.call("export", map[string]any{"format": "csv", "cover": cover}, &e); !strings.Contains(p, "1 to 100 sectors") {
		t.Error(p)
	}
}

// The end of an export must not stop the next one, also if the browser uses the same number again.
func TestSameNumber(t *testing.T) {
	_, address := start(t)
	c := connect(t, address)
	b := testTile.Bounds()
	at := position{b.MinE + 3000, b.MinN + 6000}
	l := map[string]any{"format": "geojson", "link": linkQuery{A: station{at, 20, 23, 20, 0}, B: station{position{at[0] + 30, at[1]}, 20, 23, 20, 0}, GHz: 5.8, MHz: 40, SNR: 20}}
	for i := range 3000 {
		var e exportResult
		if p := c.call("export", l, &e); p != "" {
			t.Fatal(i, p)
		}
	}
}

// TestViews makes sure that a zoom back to an earlier part finds the values of that part.
func TestViews(t *testing.T) {
	grid := func(step float64, east int) *lossGrid {
		return &lossGrid{w: 10, h: 10, east: east, north: 9, step: step, samples: fineSamples, received: make([]float32, 100), angle: make([]float32, 100)}
	}
	c, k := lossCache{most: 250, views: true}, lossKey{version: "a"}
	c.put(k, grid(10, 0))
	c.put(k, grid(2.5, 100))
	has := func(step float64, east int) bool {
		f := c.known(k, link.Area{Step: step, Samples: fineSamples})
		if f == nil {
			return false
		}
		_, _, ok := f(east, 5)
		return ok
	}
	if !has(10, 5) || !has(2.5, 105) || has(10, 50) {
		t.Error("the values of the two parts are not there")
	}
	if c.known(k, link.Area{Step: 10, Samples: usualSamples}) != nil || c.known(k, link.Area{Step: 10, Samples: fineSamples, Rough: true}) != nil || c.known(lossKey{version: "b"}, link.Area{Step: 10, Samples: fineSamples}) != nil {
		t.Error("values of another calculation")
	}
	c.put(k, grid(2.5, 200)) // over the limit
	if has(10, 5) || !has(2.5, 105) || !has(2.5, 205) {
		t.Error("the oldest grid must go")
	}
}

// TestPaint compares a picture with a smooth scale with the values of the GeoTIFF.
func TestPaint(t *testing.T) {
	_, address := start(t)
	c := connect(t, address)
	b := testTile.Bounds()
	a := typicalAntennas()[1]
	cover := map[string]any{"clientHeight": 8, "step": 20, "clientGain": 18, "clientPower": 20, "sectors": []sectorSite{{Site: position{b.MinE + 3000, b.MinN + 6000}, Height: 30, Radius: 1500, GHz: 5.8, MHz: 20, SNR: 20, Sector: sector{antenna: a}, Gain: 17, Power: 23}}}
	get := func(format string) []byte {
		t.Helper()
		var e exportResult
		if p := c.call("export", map[string]any{"format": format, "cover": cover}, &e); p != "" {
			t.Fatal(p)
		}
		r, err := http.Get("http://" + address + e.URL)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		o, _ := io.ReadAll(r.Body)
		return o
	}
	tif := get("tif")
	for _, x := range []struct {
		mode string
		low  float64
		base float64
	}{{"signal", -90, 0}, {"snr", 0, -95}, {"margin", -10, -72}} { // the client has 3 dB less power
		p := paint{x.mode, []stop{{x.low, "#000000"}, {x.low + 20, "#ff0000"}, {x.low + 40, "#ffff00"}}}
		cover["paint"] = p
		o := get("png")
		z, err := zip.NewReader(bytes.NewReader(o), int64(len(o)))
		if err != nil {
			t.Fatal(err)
		}
		f, _ := z.Open("coverage.png")
		m, err := png.Decode(f)
		if err != nil {
			t.Fatal(err)
		}
		w, h := m.Bounds().Dx(), m.Bounds().Dy()
		grid, colours := tif[len(tif)-4*w*h:], map[color.Color]bool{}
		for i := range w * h {
			v := float64(math.Float32frombits(binary.LittleEndian.Uint32(grid[4*i:]))) - x.base
			got := color.NRGBAModel.Convert(m.At(i%w, i/w)).(color.NRGBA)
			colours[got] = true
			if !(v >= x.low) {
				if got.A != 0 {
					t.Fatalf("%s: %.1f has the colour %v", x.mode, v, got)
				}
			} else if want := p.at(v); math.Abs(float64(got.R)-float64(want.R)) > 3 || math.Abs(float64(got.G)-float64(want.G)) > 3 || got.A != paintAlpha {
				t.Fatalf("%s: %.1f has the colour %v, not %v", x.mode, v, got, want)
			}
		}
		if len(colours) < 30 {
			t.Error(x.mode, len(colours), "colours")
		}
	}
	if o := get("kmz"); len(o) == 0 {
		t.Error("no KMZ")
	}
	for _, p := range []paint{{"x", nil}, {"snr", nil}, {"snr", []stop{{1, "#000000"}, {1, "#ffffff"}}}, {"snr", []stop{{1, "red"}, {2, "#ffffff"}}}, {"snr", []stop{{3, "#000000"}, {2, "#ffffff"}}}} {
		if p.check() == nil {
			t.Errorf("no error for %+v", p)
		}
	}
}
