package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/ridgeline/view"
)

func TestReports(t *testing.T) {
	var l []string
	s := &Server{report: quiet(func(f string, a ...any) { l = append(l, fmt.Sprintf(f, a...)) })}
	for range 3 {
		s.failed("link", fmt.Errorf("tile 1/2: %w", ridgeline.ErrCorrupt))
		s.failed("link", errors.New("the path is longer than 150 km")) // a mistake of the user
	}
	if len(l) != 1 || !strings.Contains(l[0], "tile 1/2") {
		t.Error(l)
	}

	// each call gets an answer, also if the result is not a JSON value
	q := &session{s: s, other: make(chan message, 1)}
	q.reply(t.Context(), answer{ID: 7, Result: math.NaN()})
	var a answer
	if err := json.Unmarshal((<-q.other).b, &a); err != nil || a.ID != 7 || a.Error == "" {
		t.Error(a, err)
	}
}

// The browsers get a message when the climate file changes, although the terrain is the same.
func TestClimateChange(t *testing.T) {
	dir, address := start(t)
	c := connect(t, address)
	s := c.state(func(e stateEvent) bool { return e.Ready == e.Tiles })
	if !s.Climate {
		t.Fatal("no climate")
	}
	p := filepath.Join(dir, ridgeline.ClimateFile)
	if err := os.Rename(p, p+".old"); err != nil {
		t.Fatal(err)
	}
	if e := c.state(func(e stateEvent) bool { return !e.Climate }); e.Version != s.Version {
		t.Error("the version of the terrain changed")
	}
}

// A tile of an old version must not look complete, because the browser would keep it under the new version.
func TestOldTiles(t *testing.T) {
	for _, x := range []struct {
		version     string
		flags, want byte
	}{{"new", 0, 0}, {"old", 0, flagPartial}, {"old", flagFailed, flagFailed}} {
		r := record{item{1, view.Key{Level: 3}}, x.version, x.flags, &view.Tile{}}
		if b := r.appendTo(nil, "new"); b[itemSize] != x.want {
			t.Errorf("%+v: % x", x, b)
		}
	}
}
