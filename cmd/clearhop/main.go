// Command clearhop plans radio links over open elevation data of Poland.
package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"syscall"

	"charm.land/fang/v2"
	"github.com/spf13/cobra"

	"github.com/consi/clearhop/ridgeline"
)

// version comes from the tag of the release: go build -ldflags "-X main.version=1.2.3".
var version = ""

// programVersion also knows the version after "go install ...@v1.2.3".
func programVersion() string {
	if version != "" {
		return version
	}
	if i, ok := debug.ReadBuildInfo(); ok {
		if v, ok := strings.CutPrefix(i.Main.Version, "v"); ok && !strings.ContainsAny(v, "-+") {
			return v
		}
	}
	return "dev"
}

// app has the global flags and the output.
type app struct {
	data, glyphs       string
	json, noColor, yes bool
	ui                 *ui
}

func main() {
	signals := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup ignores it, and that must stay so
		signals = append(signals, syscall.SIGHUP)
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	defer stop()
	context.AfterFunc(ctx, stop) // a second signal stops the program at once
	a := &app{}
	if err := fang.Execute(ctx, a.root(), fang.WithVersion(programVersion()), fang.WithColorSchemeFunc(scheme)); err != nil {
		stop()
		if errors.Is(err, context.Canceled) {
			os.Exit(130)
		}
		os.Exit(1)
	}
}

func (a *app) root() *cobra.Command {
	c := &cobra.Command{
		Use:   "clearhop",
		Short: "RF planner for Poland",
		Long: "Clearhop is an RF planner for Poland. It uses the elevation data of GUGiK for links and coverage from 30 MHz to 100 GHz.\n" +
			"Designed by Marek Wajdzik SP9UP.\n\n" +
			"Get the data for your area with \"clearhop doctor fetch\". Then \"clearhop web\" works offline.",
		Example: `clearhop doctor fetch county:1404
clearhop web`,
		PersistentPreRunE: func(*cobra.Command, []string) (err error) {
			a.ui, err = newUI(a.glyphs, a.noColor)
			return
		},
	}
	f := c.PersistentFlags()
	f.StringVar(&a.data, "data", defaultData(), "data directory (or CLEARHOP_DATA)")
	f.StringVar(&a.glyphs, "glyphs", env("CLEARHOP_GLYPHS", "auto"), "symbols: auto, powerline, unicode or ascii")
	f.BoolVar(&a.noColor, "no-color", false, "do not use colours")
	f.BoolVar(&a.json, "json", false, "write JSON for scripts")
	c.RegisterFlagCompletionFunc("glyphs", cobra.FixedCompletions([]string{"auto", "powerline", "unicode", "ascii"}, cobra.ShellCompDirectiveNoFileComp))
	c.AddCommand(a.doctor(), a.web())
	return c
}

func env(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}
func defaultData() string {
	if v := os.Getenv("CLEARHOP_DATA"); v != "" {
		return v
	}
	if v := os.Getenv("XDG_DATA_HOME"); v != "" {
		return filepath.Join(v, "clearhop")
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return "clearhop-data"
	}
	return filepath.Join(h, ".local", "share", "clearhop")
}

// store opens the data for reading.
func (a *app) store() (*ridgeline.Store, error) {
	s, err := ridgeline.Open(a.data, ridgeline.Options{})
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("there is no data in " + a.data + "; run \"clearhop doctor fetch AREA\" first")
	}
	return s, err
}
