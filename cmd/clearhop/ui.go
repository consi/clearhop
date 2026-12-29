package main

import (
	"encoding/json"
	"fmt"
	"image/color"
	"io"
	"os"
	"strings"

	"charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"charm.land/lipgloss/v2/table"
	"github.com/charmbracelet/colorprofile"
	"golang.org/x/term"
)

// The palette is a hypsometric tint: water, lowland, upland and peak.
var (
	cWater  = lipgloss.Color("#3E8EDE")
	cGreen  = lipgloss.Color("#4FA66A")
	cYellow = lipgloss.Color("#D9A441")
	cRed    = lipgloss.Color("#D1495B")
	cInk    = lipgloss.Color("#10202B")
	cPaper  = lipgloss.Color("#F4F1E8")
	cDim    = lipgloss.Color("#7C8A94")
)

func scheme(c lipgloss.LightDarkFunc) fang.ColorScheme {
	s := fang.DefaultColorScheme(c)
	s.Title, s.Program, s.Command, s.Flag = cWater, cWater, cGreen, cYellow
	s.ErrorHeader = [2]color.Color{cPaper, cRed}
	return s
}

// glyphs are the symbols for one level of terminal support.
type glyphs struct {
	right, left, ok, warn, bad, bullet, full, empty, half string
	border                                                lipgloss.Border
}

var glyphSets = map[string]glyphs{
	"powerline": {"\ue0b0", "\ue0b2", "✔", "▲", "✘", "\ue0b1", "█", "░", "▀", lipgloss.RoundedBorder()},
	"unicode":   {"▌", "▐", "✔", "▲", "✘", "›", "█", "░", "▀", lipgloss.RoundedBorder()},
	"ascii":     {" ", " ", "ok", "!", "x", ">", "#", ".", "", lipgloss.ASCIIBorder()},
}

type ui struct {
	glyphs
	w     *colorprofile.Writer
	tty   bool
	width int
	ascii bool
}

// newUI selects the symbols. A program cannot ask a terminal for its font, so "auto" uses powerline symbols only in terminals
// that draw them without a special font.
func newUI(set string, noColor bool) (*ui, error) {
	if set == "auto" {
		set = "unicode"
		loc := strings.ToUpper(env("LC_ALL", env("LC_CTYPE", os.Getenv("LANG"))))
		switch strings.ToLower(os.Getenv("TERM_PROGRAM")) {
		case "ghostty", "wezterm", "kitty", "iterm.app":
			set = "powerline"
		default:
			if os.Getenv("KITTY_WINDOW_ID") != "" {
				set = "powerline"
			} else if loc != "" && !strings.Contains(loc, "UTF") || os.Getenv("TERM") == "dumb" {
				set = "ascii"
			}
		}
	}
	g, ok := glyphSets[set]
	if !ok {
		return nil, fmt.Errorf("unknown value %q for --glyphs; use auto, powerline, unicode or ascii", set)
	}
	u := &ui{glyphs: g, w: colorprofile.NewWriter(os.Stdout, os.Environ()), ascii: set == "ascii", width: 100}
	u.tty = term.IsTerminal(int(os.Stdout.Fd()))
	if w, _, err := term.GetSize(int(os.Stdout.Fd())); err == nil && w > 0 {
		u.width = w
	}
	if noColor && u.w.Profile > colorprofile.ASCII {
		u.w.Profile = colorprofile.ASCII
	}
	return u, nil
}

func (u *ui) println(s ...any) { fmt.Fprintln(u.w, s...) }

// segment is one part of a powerline bar.
type segment struct {
	text string
	bg   color.Color
}

// bar prints a title line. The symbols between the segments have the colours of both neighbours.
func (u *ui) bar(s ...segment) {
	var o strings.Builder
	for i, p := range s {
		fg := cInk
		if p.bg == cRed || p.bg == cInk {
			fg = cPaper
		}
		o.WriteString(lipgloss.NewStyle().Background(p.bg).Foreground(fg).Bold(i == 0).Render(" " + p.text + " "))
		sep := lipgloss.NewStyle().Foreground(p.bg)
		if i+1 < len(s) {
			sep = sep.Background(s[i+1].bg)
		}
		o.WriteString(sep.Render(u.right))
	}
	u.println(o.String())
}

func dim(s string) string { return lipgloss.NewStyle().Foreground(cDim).Render(s) }

type level uint8

const (
	good level = iota
	attention
	failed
)

func (u *ui) mark(l level) string {
	switch l {
	case attention:
		return lipgloss.NewStyle().Foreground(cYellow).Render(u.warn)
	case failed:
		return lipgloss.NewStyle().Foreground(cRed).Render(u.bad)
	}
	return lipgloss.NewStyle().Foreground(cGreen).Render(u.ok)
}

// table prints rows. The columns in right are aligned to the right.
func (u *ui) table(head []string, rows [][]string, right ...int) {
	t := table.New().Border(u.border).BorderColumn(false).BorderStyle(lipgloss.NewStyle().Foreground(cDim)).Headers(head...).Rows(rows...).
		StyleFunc(func(row, col int) lipgloss.Style {
			s := lipgloss.NewStyle().Padding(0, 1)
			for _, r := range right {
				if r == col {
					s = s.Align(lipgloss.Right)
				}
			}
			if row == table.HeaderRow {
				return s.Bold(true).Foreground(cWater)
			}
			return s
		})
	u.println(t.String())
}

// check is one line of a status table.
type check struct {
	Name   string `json:"check"`
	Result string `json:"result"`
	Level  level  `json:"-"`
	Status string `json:"status"`
	Hint   string `json:"hint,omitempty"`
}

func (u *ui) checks(l []check) (worst level) {
	var rows [][]string
	for _, c := range l {
		r := c.Result
		if c.Hint != "" {
			r += "\n" + dim(c.Hint)
		}
		rows = append(rows, []string{u.mark(c.Level), c.Name, r})
		worst = max(worst, c.Level)
	}
	u.table([]string{"", "Check", "Result"}, rows)
	return
}

func writeJSON(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// meter draws a bar for a value from 0 to 1.
func (u *ui) meter(v float64, width int, c color.Color) string {
	n := max(0, min(width, int(v*float64(width)+.5)))
	return lipgloss.NewStyle().Foreground(c).Render(strings.Repeat(u.full, n)) + dim(strings.Repeat(u.empty, width-n))
}

func size(b int64) string {
	switch {
	case b >= 1e12:
		return fmt.Sprintf("%.2f TB", float64(b)/1e12)
	case b >= 1e9:
		return fmt.Sprintf("%.2f GB", float64(b)/1e9)
	case b >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(b)/1e6)
	case b >= 1e3:
		return fmt.Sprintf("%.0f KB", float64(b)/1e3)
	}
	return fmt.Sprintf("%d B", b)
}
func percent(v float64) string { return fmt.Sprintf("%.1f %%", 100*v) }

func plural(n int, one string) string {
	if n == 1 {
		return "1 " + one
	}
	if strings.HasSuffix(one, "y") {
		return fmt.Sprintf("%d %sies", n, one[:len(one)-1])
	}
	return fmt.Sprintf("%d %ss", n, one)
}
