package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/consi/clearhop/gugik"
)

func sortedKeys[V any](m map[string]V) (o []string) {
	for k := range m {
		o = append(o, k)
	}
	sort.Strings(o)
	return
}

// tracker collects the events of the installer.
type tracker struct {
	mu                  sync.Mutex
	files, tiles, retry int
	bytes               int64
	now                 string // tile in work
	start               time.Time
}

func (t *tracker) observe(e gugik.Event) (line string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch e.Kind {
	case gugik.Received:
		t.bytes += e.Bytes
	case gugik.FileDone:
		t.files++
	case gugik.Retrying:
		t.retry++
		return "again: " + e.Name + ": " + e.Err.Error()
	case gugik.TileStart:
		t.now = e.Name
	case gugik.TileDone:
		t.now = ""
		t.tiles++
		return fmt.Sprintf("tile %s: %s", e.Name, size(e.Bytes))
	case gugik.TileFailed:
		t.now = ""
		return "not built: " + e.Err.Error()
	case gugik.TileGone:
		t.tiles++
		return fmt.Sprintf("tile %s: deleted", e.Name)
	}
	return ""
}

// run does the work with a progress display on a terminal, and with plain lines in other places.
func (a *app) run(ctx context.Context, in *gugik.Installer, jobs []gugik.TileJob, p plan) error {
	t := &tracker{start: time.Now()}
	if !a.ui.tty || a.json {
		in.Observe = func(e gugik.Event) {
			if s := t.observe(e); s != "" {
				t.mu.Lock()
				fmt.Fprintf(os.Stderr, "%s  files %d/%d  %s  %s\n", time.Now().Format("15:04:05"), t.files, p.Files, size(t.bytes), s)
				t.mu.Unlock()
			}
		}
		return in.Run(ctx, jobs)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	m := &progress{t: t, p: p, tiles: len(jobs), ui: a.ui, cancel: cancel}
	prog := tea.NewProgram(m, tea.WithOutput(os.Stderr), tea.WithoutSignalHandler())
	in.Observe = func(e gugik.Event) {
		if s := t.observe(e); s != "" {
			go prog.Println(s)
		}
	}
	done := make(chan error, 1)
	go func() {
		err := in.Run(ctx, jobs)
		done <- err
		prog.Send(finished{})
	}()
	if _, err := prog.Run(); err != nil {
		cancel()
		return errors.Join(err, <-done)
	}
	return <-done
}

// count shows how many questions of a client have an answer. The returned function ends the line.
func (a *app) count(cl *gugik.Client, title string) (end func()) {
	start, last, shown := time.Now(), time.Time{}, false
	fmt.Fprint(os.Stderr, title)
	if !a.ui.tty {
		fmt.Fprintln(os.Stderr)
	}
	cl.Progress = func(done, total int) {
		wait := 100 * time.Millisecond
		if !a.ui.tty {
			wait = 30 * time.Second
		}
		now := time.Now()
		if total < 2 || done < total && now.Sub(last) < wait || !a.ui.tty && now.Sub(start) < wait {
			return
		}
		last = now
		s := fmt.Sprintf("%d/%d", done, total)
		if el := now.Sub(start); el > 5*time.Second && done < total {
			s += fmt.Sprintf(", %s left", (el * time.Duration(total-done) / time.Duration(done)).Round(time.Second))
		}
		if !a.ui.tty {
			fmt.Fprintln(os.Stderr, s)
			return
		}
		shown = true
		full := 24 * done / total
		fmt.Fprintf(os.Stderr, "\r%s  %s%s %s\033[K", title, strings.Repeat(a.ui.full, full), strings.Repeat(a.ui.empty, 24-full), s)
	}
	return func() {
		cl.Progress = nil
		if shown {
			fmt.Fprintf(os.Stderr, "\r%s\033[K", title)
		}
		if a.ui.tty {
			fmt.Fprintln(os.Stderr)
		}
	}
}

type (
	finished struct{}
	tick     time.Time
)

type progress struct {
	t      *tracker
	p      plan
	tiles  int
	ui     *ui
	cancel func()
	stop   bool
}

func next() tea.Cmd {
	return tea.Tick(200*time.Millisecond, func(t time.Time) tea.Msg { return tick(t) })
}

func (m *progress) Init() tea.Cmd { return next() }

func (m *progress) Update(v tea.Msg) (tea.Model, tea.Cmd) {
	switch v := v.(type) {
	case finished:
		return m, tea.Quit
	case tick:
		return m, next()
	case tea.WindowSizeMsg:
		m.ui.width = v.Width
	case tea.KeyPressMsg:
		if s := v.String(); s == "ctrl+c" || s == "q" {
			m.stop = true
			m.cancel()
		}
	}
	return m, nil
}

func (m *progress) View() tea.View {
	t := m.t
	t.mu.Lock()
	defer t.mu.Unlock()
	w := max(10, min(40, m.ui.width-50))
	var o strings.Builder
	el := time.Since(t.start)
	speed := float64(t.bytes) / max(1, el.Seconds())
	total := float64(max(m.p.Bytes, t.bytes, 1))
	left := ""
	if t.files < m.p.Files && speed > 0 && el > 10*time.Second {
		left = "  " + (time.Duration((total-float64(t.bytes))/speed) * time.Second).Round(time.Minute).String() + " left"
	}
	fmt.Fprintf(&o, "Download %s %d/%d files  %s  %s/s%s\n", m.ui.meter(float64(t.files)/float64(max(1, m.p.Files)), w, cWater), t.files, m.p.Files, size(t.bytes), size(int64(speed)), left)
	fmt.Fprintf(&o, "Build    %s %d/%d tiles", m.ui.meter(float64(t.tiles)/float64(max(1, m.tiles)), w, cGreen), t.tiles, m.tiles)
	if t.now != "" {
		o.WriteString("  now " + t.now)
	}
	o.WriteString("\n")
	msg := fmt.Sprintf("%s  %s  press q to stop, the work continues later", el.Round(time.Second), plural(t.retry, "retry"))
	if m.stop {
		msg = "stopping"
	}
	o.WriteString(dim(msg))
	return tea.NewView(o.String())
}
