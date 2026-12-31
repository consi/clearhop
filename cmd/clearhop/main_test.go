package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/consi/clearhop/gugik"
	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/poland"
)

// run starts the program with arguments and returns its standard output.
func run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	old := os.Stdout
	f, err := os.CreateTemp(t.TempDir(), "out")
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = f
	defer func() { os.Stdout = old; f.Close() }()
	c := (&app{}).root()
	c.SetArgs(args)
	c.SilenceErrors, c.SilenceUsage = true, true
	c.SetOut(&bytes.Buffer{})
	c.SetErr(&bytes.Buffer{})
	err = c.ExecuteContext(t.Context())
	b, _ := os.ReadFile(f.Name())
	return string(b), err
}

// flat is ground at 100 m with a wall.
type flat struct{}

func (flat) Rows(_ context.Context, _, _ int, t, o []int32) error {
	for i := range t {
		t[i], o[i] = 10000, 0
		if i%ridgeline.TileSize == 9000 {
			o[i] = 4000
		}
	}
	return nil
}

func TestExchange(t *testing.T) {
	from, to, files := t.TempDir(), t.TempDir(), t.TempDir()
	id := ridgeline.TileID{E: 32, N: 30} // counties 1404 and 1419
	c := make([]uint8, ridgeline.TileSize/8*ridgeline.TileSize/8)
	for i := range c {
		c[i] = 1
	}
	d, _, err := ridgeline.EncodeTile(t.Context(), ridgeline.TileSpec{ID: id, Sources: []ridgeline.Source{{Kind: ridgeline.NoData}, {Kind: ridgeline.LidarEVRF, Year: 2025, StepCM: 100, SigmaTerrain: 3, SigmaSurface: 3, License: "GUGiK"}}, CellSource: c}, flat{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ridgeline.WriteTile(from, id, d); err != nil {
		t.Fatal(err)
	}
	do := func(want string, fail bool, args ...string) {
		t.Helper()
		out, err := run(t, args...)
		if fail != (err != nil) {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		if err != nil {
			out = err.Error()
		}
		if !strings.Contains(out, want) {
			t.Errorf("%v: %q is not in %q", args, want, out)
		}
	}
	if err := os.WriteFile(filepath.Join(from, ridgeline.ClimateFile), climateFile(t), 0o644); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(files, "x.rlef")
	unlock, err := gugik.Lock(from) // an old program changes the data
	if err != nil {
		t.Fatal(err)
	}
	do("municipality:140401", false, "doctor", "export", f, "--data", from, "--json")
	unlock()
	do("climate.lpb", false, "doctor", "inspect", f)
	do("exists", true, "doctor", "export", f, "--data", from)
	srv := httptest.NewServer(http.FileServer(http.Dir(files)))
	defer srv.Close()
	url := srv.URL + "/x.rlef"
	do("municipality:140401", false, "doctor", "import", "--peek", url, "county:1404")
	do("no data", true, "doctor", "import", "--peek", url, "county:0201")
	do("GUGiK", false, "doctor", "inspect", f)
	if l, _ := filepath.Glob(filepath.Join(to, "*")); len(l) != 0 {
		t.Error("a look at the file changed the data directory:", l)
	}
	do("--yes", true, "doctor", "import", url, "county:1404", "--data", to, "--no-climate")
	share, e1 := gugik.Share(to)
	unlock, e2 := gugik.LockFetch(to) // a fetch is in work
	if err := errors.Join(e1, e2); err != nil {
		t.Fatal(err)
	}
	do("another fetch", true, "doctor", "remove", "county:1404", "--data", to, "--yes")
	do("1 tile", false, "doctor", "import", url, "county:1404", "--data", to, "--no-climate", "--yes")
	unlock()
	share()
	do("0 tiles", false, "doctor", "import", url, "county:1404", "--data", to, "--no-climate", "--yes")
	do("1 tile", false, "doctor", "import", f, "--data", to, "--no-climate", "--yes")
	do("complete", false, "doctor", "--data", to)
	do("1 tile correct", false, "doctor", "verify", "--deep", "--data", to)
	if b, err := os.ReadFile(filepath.Join(to, ridgeline.ClimateFile)); err != nil || !bytes.Equal(b, climateFile(t)) {
		t.Error("the import has no climate:", err)
	}
	old, err := os.ReadFile(id.Path(to))
	if err != nil {
		t.Fatal(err)
	}
	// a damaged copy must not change the data
	b, _ := os.ReadFile(f)
	b[len(b)-len(climateFile(t))-9] ^= 1
	bad := filepath.Join(files, "bad.rlef")
	os.WriteFile(bad, b, 0o644)
	fresh := t.TempDir()
	do("checksum", true, "doctor", "import", bad, "--data", fresh, "--no-climate", "--yes")
	if l, _ := filepath.Glob(filepath.Join(fresh, "base", "*", "*")); len(l) != 0 {
		t.Error("damaged data is installed:", l)
	}
	do("circle", true, "doctor", "import", f, "52.4,19.4+5km", "--data", to)
	if now, _ := os.ReadFile(id.Path(to)); !bytes.Equal(old, now) {
		t.Error("the tile changed")
	}
}

func climateFile(t *testing.T) []byte {
	c := ridgeline.Climate{North: 55, West: 14, Step: 11, W: 2, H: 2}
	for name, v := range map[string]float64{"rain001": 27, "dn65": -163, "dndz": -300, "dn50": -39, "dnsup": 60, "dnsub": 20, "rain6h": 35, "rainyear": 580, "rainconv": .25, "isotherm": 2.4, "vapour": 7, "foes01": 9, "foes1": 6, "foes10": 4, "foes50": 2, "tropo": 6} {
		c.Fields = append(c.Fields, ridgeline.Field{Name: name, Scale: 100, Values: []float64{v, v, v, v}})
	}
	slices.SortFunc(c.Fields, func(a, b ridgeline.Field) int { return strings.Compare(a.Name, b.Name) }) // a map has no fixed sequence
	b, err := c.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCommands(t *testing.T) {
	dir := t.TempDir()
	for name, b := range poland.Files() {
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ridgeline.ClimateFile), climateFile(t), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		args string
		want string // in the output, or in the error if fail is set
		fail bool
	}{
		{"doctor", "no areas", false},
		{"doctor --json", `"checks"`, false},
		{"doctor areas gostyniński", "county:1404", false},
		{"doctor areas --json 1404", `"county:1404"`, false},
		{"doctor areas atlantis", "nothing found", true},
		{"doctor inspect borders.lpb", "3227", false},
		{"doctor inspect climate.lpb", "rain001", false},
		{"doctor inspect climate.lpb --json", `"Fields"`, false},
		{"doctor inspect 30/21", "no such file", true},
		{"doctor verify", "0 tiles correct", false},
		{"doctor remove county:1404 --yes", "not installed", true},
		{"doctor fetch atlantis", "nothing found", true},
		{"doctor fetch county:1404 --jobs 99", "--jobs", true},
		{"doctor --glyphs emoji", "--glyphs", true},
		{"doctor climate nothing.zip", "nothing.zip", true},
	} {
		out, err := run(t, append(strings.Fields(c.args), "--data", dir)...)
		if c.fail != (err != nil) {
			t.Errorf("%s: error %v", c.args, err)
			continue
		}
		if err != nil {
			out = err.Error()
		}
		if !strings.Contains(out, c.want) {
			t.Errorf("%s: %q is not in %q", c.args, c.want, out)
		}
	}
	if out, _ := run(t, "doctor", "--data", dir, "--glyphs", "ascii", "--no-color"); strings.ContainsAny(out, "\x1b╭✔") {
		t.Errorf("ASCII output has other symbols: %q", out)
	}
}

func TestAnswer(t *testing.T) {
	for s, want := range map[string]bool{"y\n": true, " YES \n": true, "n\n": false, "\n": false} {
		if ok, err := answer(t.Context(), strings.NewReader(s)); ok != want || err != nil {
			t.Errorf("%q: %v %v", s, ok, err)
		}
	}
	r, w, err := os.Pipe() // nobody writes an answer
	if err != nil {
		t.Fatal(err)
	}
	defer func() { w.Close(); r.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(20*time.Millisecond, cancel)
	if ok, err := answer(ctx, r); ok || !errors.Is(err, context.Canceled) {
		t.Error("Ctrl-C at the question:", ok, err)
	}
}

func TestLockCache(t *testing.T) {
	a, b, cache := t.TempDir(), t.TempDir(), filepath.Join(t.TempDir(), "cache")
	unlock, err := gugik.Lock(a)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if u, err := lockCache(a, a); err != nil {
		t.Error("the cache is the data directory:", err)
	} else {
		u()
	}
	u, err := lockCache(a, cache)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockCache(b, cache); !errors.Is(err, gugik.ErrLocked) {
		t.Error("two processes use one cache:", err)
	}
	u()
}

// TestProblems damages and deletes tiles of two areas that are far from each other.
func TestProblems(t *testing.T) {
	dir, files := t.TempDir(), t.TempDir()
	near, far := ridgeline.TileID{E: 32, N: 30}, ridgeline.TileID{E: 38, N: 30}
	c := bytes.Repeat([]byte{1}, ridgeline.TileSize/8*ridgeline.TileSize/8)
	for _, id := range []ridgeline.TileID{near, far} {
		d, _, err := ridgeline.EncodeTile(t.Context(), ridgeline.TileSpec{ID: id, Sources: []ridgeline.Source{{Kind: ridgeline.NoData}, {Kind: ridgeline.LidarEVRF, Year: 2025, StepCM: 100, SigmaTerrain: 3, SigmaSurface: 3}}, CellSource: c}, flat{})
		if err != nil {
			t.Fatal(err)
		}
		if err := ridgeline.WriteTile(files, id, d); err != nil {
			t.Fatal(err)
		}
	}
	f := filepath.Join(files, "x.rlef")
	must := func(args ...string) string {
		t.Helper()
		out, err := run(t, args...)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out
	}
	must("doctor", "export", f, "--data", files)
	must("doctor", "import", f, "--data", dir, "--no-climate", "--yes")
	b, _ := os.ReadFile(near.Path(dir))
	b[len(b)/2] ^= 0xff
	os.WriteFile(near.Path(dir), b, 0o644)
	box := func(id ridgeline.TileID) string {
		b := id.Bounds()
		return fmt.Sprintf("bbox:%.0f,%.0f,%.0f,%.0f", b.MinE+5000, b.MinN+5000, b.MinE+6000, b.MinN+6000)
	}
	must("doctor", "verify", box(far), "--data", dir)
	out, err := run(t, "doctor", "verify", box(near), "--data", dir)
	if err == nil || !strings.Contains(out, "32/30") || !strings.Contains(out, "doctor import "+f+" poland") {
		t.Error("verify of the damaged tile:", err, out)
	}
	if out := must("doctor", "import", f, "--data", dir, "--no-climate", "--yes"); !strings.Contains(out, "1 tile") {
		t.Error("the import did not repair the tile:", out)
	}
	must("doctor", "verify", "--deep", "--data", dir)

	if err := os.Remove(far.Path(dir)); err != nil {
		t.Fatal(err)
	}
	must("doctor", "verify", box(near), "--data", dir)
	if out, err := run(t, "doctor", "verify", box(far), "--data", dir, "--json"); err == nil || !strings.Contains(out, "missing") {
		t.Error("verify of the missing tile:", err, out)
	}
	if out, err := run(t, "doctor", "--data", dir, "--json"); err == nil || !strings.Contains(out, `"failed"`) {
		t.Error("doctor --json has no error for a failed check:", out)
	}
	if out, err := run(t, "doctor", "--data", dir); err == nil {
		t.Error("doctor has no error for a failed check:", out)
	}
}

func TestOldExports(t *testing.T) {
	dir := t.TempDir()
	old, now := filepath.Join(dir, ".export-1"), filepath.Join(dir, ".export-2")
	for _, p := range []string{old, now} {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-2 * time.Hour)
	os.Chtimes(old, past, past)
	if l := oldExports(dir); !slices.Equal(l, []string{old}) {
		t.Error(l)
	}
}
