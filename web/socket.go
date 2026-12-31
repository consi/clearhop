package web

import (
	"bytes"
	"compress/flate"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/consi/clearhop/ridgeline/view"
)

// Message types, see PROTOCOL.md.
const (
	msgWant    = 1
	msgCancel  = 2
	msgTiles   = 1
	msgBorders = 2
	msgCover   = 3
	msgText    = 4 // a long answer

	flagPartial = 1 // of a tile: ask again after the next state
	flagFailed  = 2

	itemSize   = 6
	borderBit  = 1 << 7    // in the planes of an item: the boundaries, not a raster
	maxQueue   = 4096      // items
	frameBytes = 48 << 10  // tiles go together in frames of approximately this size
	readLimit  = 256 << 10 // bytes of one message from a browser
	longText   = 8 << 10   // an answer with more bytes goes with compression
)

// item is a request for some planes of one tile.
type item struct {
	planes uint8
	key    view.Key
}

func readItem(b []byte) item {
	le := binary.LittleEndian
	return item{b[0], view.Key{Level: b[1], X: le.Uint16(b[2:]), Y: le.Uint16(b[4:])}}
}

// session is the connection of one browser.
type session struct {
	s     *Server
	c     *websocket.Conn
	mu    sync.Mutex
	queue []item
	wake  chan struct{}
	tiles chan record
	other chan message
	files chan struct{} // exports of this browser at the same time
	maps  sync.Mutex    // for the sending of coverage maps, see sendRows
	// q.mu protects these, too.
	stop    map[string]context.CancelFunc // ends the work of a method, or of an export with this number
	details lossCache                     // the last detail maps
	held    []uint32                      // the numbers of the last detail maps that the browser has
}

// record is a tile that is ready to go. The writer copies it into a frame, and this is its only copy.
type record struct {
	item
	version string // of the data
	flags   byte
	tile    *view.Tile
}

// appendTo writes the record. The state goes before tiles that wait, and the browser stores tiles for the version in the last
// state, which is known. So a tile of another version must not look complete.
func (r *record) appendTo(b []byte, known string) []byte {
	if r.version != known && r.flags == 0 {
		r.flags = flagPartial
	}
	le := binary.LittleEndian
	b = append(le.AppendUint16(le.AppendUint16(append(b, r.planes, r.key.Level), r.key.X), r.key.Y), r.flags)
	for p, d := range r.tile.Plane {
		if r.planes>>p&1 == 1 {
			b = append(binary.AppendUvarint(b, uint64(len(d))), d...)
		}
	}
	return b
}

type message struct {
	kind    websocket.MessageType
	b       []byte
	version string // of a state event
}

func (s *Server) socket(w http.ResponseWriter, r *http.Request) {
	// Accept refuses pages from other origins. The tiles are compressed, so the compression of the protocol has no use.
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return // Accept sent the answer
	}
	defer c.CloseNow()
	c.SetReadLimit(readLimit)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	q := &session{s: s, c: c, wake: make(chan struct{}, 1), tiles: make(chan record, 4), other: make(chan message, 4), files: make(chan struct{}, 1), details: lossCache{most: 10 * mostPlaces, views: true}, stop: map[string]context.CancelFunc{}}
	var wg sync.WaitGroup
	run := func(f func(context.Context) error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer cancel()
			f(ctx)
		}()
	}
	run(q.write)
	run(q.state)
	for range max(2, min(8, runtime.GOMAXPROCS(0))) {
		run(q.work)
	}
	err = q.read(ctx)
	cancel()
	wg.Wait()
	if errors.Is(err, errProtocol) {
		c.Close(websocket.StatusPolicyViolation, err.Error())
	}
}

var errProtocol = errors.New("bad message")

func (q *session) read(ctx context.Context) error {
	calls := make(chan struct{}, 8) // calculations of one browser at the same time
	for {
		kind, b, err := q.c.Read(ctx)
		if err != nil {
			return err
		}
		if kind == websocket.MessageText {
			var r request
			if err := json.Unmarshal(b, &r); err != nil {
				return errProtocol
			}
			switch r.Method {
			case "cover": // only the last map is important
				q.end("detail")
				go q.cover(q.begin(ctx, "cover"), ctx, r, q.runCover)
				continue
			case "detail":
				go q.cover(q.begin(ctx, "detail"), ctx, r, q.runDetail)
				continue
			case "stop":
				q.end("cover", "detail")
				continue
			case "export":
				go q.export(q.begin(ctx, exportName(r.ID)), ctx, r)
				continue
			case "cancel": // the number of the export
				var id int
				if json.Unmarshal(r.Params, &id) == nil {
					q.end(exportName(id))
				}
				continue
			}
			select {
			case calls <- struct{}{}:
			case <-ctx.Done():
				return ctx.Err()
			}
			go func() {
				defer func() { <-calls }()
				q.answer(ctx, r)
			}()
			continue
		}
		if len(b) == 0 || (len(b)-1)%itemSize != 0 || b[0] != msgWant && b[0] != msgCancel {
			return errProtocol
		}
		var l []item
		for p := b[1:]; len(p) > 0; p = p[itemSize:] {
			i := readItem(p)
			if i.key.Level > view.MaxLevel+2 || i.planes != borderBit && (i.planes == 0 || i.planes >= 1<<view.Planes) {
				return errProtocol
			}
			l = append(l, i)
		}
		q.mu.Lock()
		if b[0] == msgCancel {
			gone := map[item]bool{}
			for _, i := range l {
				gone[i] = true
			}
			q.queue = slices.DeleteFunc(q.queue, func(i item) bool { return gone[i] })
		} else { // the last request is the most important one
			q.queue = append(l, q.queue...)
			q.queue = q.queue[:min(len(q.queue), maxQueue)]
		}
		q.mu.Unlock()
		q.signal()
	}
}

// begin stops the last work with a name and returns the context of the new one.
func (q *session) begin(ctx context.Context, name string) context.Context {
	c, stop := context.WithCancel(ctx)
	q.mu.Lock()
	defer q.mu.Unlock()
	if old := q.stop[name]; old != nil {
		old()
	}
	q.stop[name] = stop
	return c
}

func (q *session) end(names ...string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for _, n := range names {
		if stop := q.stop[n]; stop != nil {
			stop()
			delete(q.stop, n)
		}
	}
}

// progress tells the browser which part of a call is complete. It is not important, so it does not wait.
func (q *session) progress(id int, done float64) {
	b, _ := json.Marshal(progressEvent{"progress", id, round(done, 3)})
	select {
	case q.other <- message{kind: websocket.MessageText, b: b}:
	default:
	}
}

type progressEvent struct {
	Event string  `json:"event"`
	ID    int     `json:"id"`
	Done  float64 `json:"done"` // 0 to 1, or below 0 = waits for the calculations of other users
}

func (q *session) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *session) next(ctx context.Context) (i item, ok bool) {
	for {
		q.mu.Lock()
		if len(q.queue) > 0 {
			i, q.queue = q.queue[0], q.queue[1:]
			more := len(q.queue) > 0
			q.mu.Unlock()
			if more {
				q.signal()
			}
			return i, true
		}
		q.mu.Unlock()
		select {
		case <-q.wake:
		case <-ctx.Done():
			return i, false
		}
	}
}

// work makes tiles until the connection ends.
func (q *session) work(ctx context.Context) error {
	for {
		i, ok := q.next(ctx)
		if !ok {
			return ctx.Err()
		}
		if i.planes == borderBit {
			b := append([]byte{msgBorders, i.key.Level}, binary.LittleEndian.AppendUint32(nil, uint32(i.key.X)|uint32(i.key.Y)<<16)...)
			if err := q.send(ctx, websocket.MessageBinary, q.s.borders(b, i.key)); err != nil {
				return err
			}
			continue
		}
		version, _, _ := q.s.engine.State()
		t, err := q.s.engine.Tile(ctx, i.key)
		flags := byte(0)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			q.s.report("tile %v: %v", i.key, err)
			t, flags = &view.Tile{}, flagFailed
		} else if t.Partial {
			flags = flagPartial
		}
		select {
		case q.tiles <- record{i, version, flags, t}:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// write sends all messages. Tiles that are ready at the same time go in one frame.
func (q *session) write(ctx context.Context) error {
	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	put := func(m message) error {
		c, done := context.WithTimeout(ctx, time.Minute)
		defer done()
		return q.c.Write(c, m.kind, m.b)
	}
	known := ""      // the version in the last state
	var frame []byte // the last frame; Write does not keep it, so the next one uses its memory
	other := func(m message) error {
		if m.version != "" {
			known = m.version
		}
		return put(m)
	}
	for {
		var err error
		select {
		case m := <-q.other: // calculations do not wait for tiles
			err = other(m)
		default:
			select {
			case m := <-q.other:
				err = other(m)
			case r := <-q.tiles:
				frame = r.appendTo(append(frame[:0], msgTiles), known)
				for more := true; more && len(frame) < frameBytes; {
					select {
					case x := <-q.tiles:
						frame = x.appendTo(frame, known)
					default:
						more = false
					}
				}
				err = put(message{kind: websocket.MessageBinary, b: frame})
			case <-ping.C:
				c, done := context.WithTimeout(ctx, 20*time.Second)
				err = q.c.Ping(c)
				done()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err != nil {
			return err
		}
	}
}

func (q *session) send(ctx context.Context, kind websocket.MessageType, b []byte) error {
	return q.post(ctx, message{kind: kind, b: b})
}
func (q *session) post(ctx context.Context, m message) error {
	select {
	case q.other <- m:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// reply sends the answer to a call. The browser waits for each answer, so there is one in all cases.
func (q *session) reply(ctx context.Context, a answer) {
	b, err := json.Marshal(a)
	if err != nil { // a number that is not finite
		q.s.report("call %d: %v", a.ID, err)
		b, _ = json.Marshal(answer{ID: a.ID, Error: "the calculation has no result"})
	}
	if len(b) > longText { // the lists of antennas and climate values, which a browser needs only one time
		z := bytes.NewBuffer([]byte{msgText})
		w := packers.Get().(*flate.Writer)
		w.Reset(z)
		w.Write(b)
		w.Close()
		packers.Put(w)
		q.send(ctx, websocket.MessageBinary, z.Bytes())
		return
	}
	q.send(ctx, websocket.MessageText, b)
}

// stateEvent tells the browser which data the server has.
type stateEvent struct {
	Event   string      `json:"event"`
	Program string      `json:"program"` // version of the program
	Version string      `json:"version"` // of the data
	Tiles   int         `json:"tiles"`   // store tiles
	Ready   int         `json:"ready"`   // store tiles with an overview
	Climate bool        `json:"climate"`
	Bounds  *[4]float64 `json:"bounds,omitempty"`
}

// state sends the state at the start and after each change, but not more than two times each second.
func (q *session) state(ctx context.Context) error {
	w, stop := q.s.engine.Watch()
	defer stop()
	for {
		e := stateEvent{Event: "state", Program: q.s.version}
		e.Version, e.Tiles, e.Ready = q.s.engine.State()
		if b, ok := q.s.engine.Bounds(); ok {
			e.Bounds = &[4]float64{b.MinE, b.MinN, b.MaxE, b.MaxN}
		}
		e.Climate = q.s.climateStamp() != ""
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		if err := q.post(ctx, message{websocket.MessageText, b, e.Version}); err != nil {
			return err
		}
		select {
		case <-time.After(500 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
		select {
		case <-w:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// request is a call from the browser. The answer has the same number.
type request struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}
type answer struct {
	ID     int    `json:"id"`
	Result any    `json:"result,omitempty"`
	Error  string `json:"error,omitempty"`
}

func (q *session) answer(ctx context.Context, r request) {
	a := answer{ID: r.ID}
	var err error
	if a.Result, err = q.calculate(ctx, r); err != nil {
		if ctx.Err() != nil {
			return
		}
		q.s.failed(r.Method, err)
		a.Result, a.Error = nil, err.Error()
	}
	q.reply(ctx, a) // without a place in the room, so a slow browser does not stop the others
}

func (q *session) calculate(ctx context.Context, r request) (any, error) {
	select {
	case q.s.room <- struct{}{}:
		defer func() { <-q.s.room }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	switch r.Method {
	case "point":
		return call(ctx, r.Params, q.s.point)
	case "locate":
		return call(ctx, r.Params, q.s.locate)
	case "forms":
		return call(ctx, r.Params, q.s.forms)
	case "antennas":
		return typicalAntennas(), nil
	case "antenna":
		return call(ctx, r.Params, readAntenna)
	case "climate":
		return q.s.climate()
	case "link":
		return call(ctx, r.Params, q.s.link)
	case "homes":
		return call(ctx, r.Params, q.s.homes)
	}
	return nil, fmt.Errorf("unknown method %q", r.Method)
}

func call[P, R any](ctx context.Context, b json.RawMessage, f func(context.Context, P) (R, error)) (o any, err error) {
	var p P
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return f(ctx, p)
}
