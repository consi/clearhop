package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/consi/clearhop/gugik"
	"github.com/consi/clearhop/itu"
	"github.com/consi/clearhop/ridgeline"
)

func (a *app) climate() *cobra.Command {
	return &cobra.Command{
		Use:   "climate [ZIP...]",
		Short: "Get the climate maps from the ITU",
		Long: "Climate downloads the digital maps of the recommendations ITU-R P.2001, P.453 and P.837, and keeps\n" +
			"only the part for Poland and a margin at the border. The maps are not part of the program, because the ITU does not permit\n" +
			"their redistribution. If the download is not possible, get the ZIP files with a browser and give their names.",
		Example: "clearhop doctor climate\nclearhop doctor climate ~/Downloads/R-REC-P.2001-6-*.zip ~/Downloads/R-REC-P.453-14-*.zip ~/Downloads/R-REC-P.837-8-*.zip",
		RunE: func(c *cobra.Command, args []string) error {
			unlock, err := gugik.Share(a.data)
			if err != nil {
				return err
			}
			defer unlock()
			if err := a.getClimate(c.Context(), args); err != nil {
				return err
			}
			if a.json {
				return writeJSON(os.Stdout, map[string]any{"climate": filepath.Join(a.data, ridgeline.ClimateFile)})
			}
			i, err := os.Stat(filepath.Join(a.data, ridgeline.ClimateFile))
			if err != nil {
				return err
			}
			a.ui.bar(segment{"climate", cWater}, segment{"installed", cGreen}, segment{size(i.Size()), cDim})
			return nil
		},
	}
}

// getClimate builds the climate file from the given archives. Without archives, it reads them from the server of the ITU. It
// reads only the maps, because the archives also have large programs.
func (a *app) getClimate(ctx context.Context, files []string) error {
	web := len(files) == 0
	if web {
		for _, x := range itu.Archives() {
			files = append(files, x.URL)
		}
	}
	var l []itu.Source
	for _, f := range files {
		if web {
			fmt.Fprintln(os.Stderr, "Reading maps from", f)
		}
		s, err := openSource(ctx, f, true)
		if err != nil {
			if web {
				return fmt.Errorf("%w\nget the ZIP files with a browser, then run \"clearhop doctor climate ZIP...\"", err)
			}
			return err
		}
		defer s.Close()
		l = append(l, itu.Source{ReaderAt: s, Name: f, Size: s.size})
	}
	c, err := itu.Build(l...)
	if err != nil {
		return err
	}
	b, err := c.Bytes()
	if err != nil {
		return err
	}
	return ridgeline.WriteFileAtomic(filepath.Join(a.data, ridgeline.ClimateFile), b)
}
