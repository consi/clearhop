package main

import (
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"

	"github.com/spf13/cobra"

	"github.com/consi/clearhop/ridgeline"
	"github.com/consi/clearhop/web"
)

func (a *app) web() *cobra.Command {
	var listen string
	var open bool
	c := &cobra.Command{
		Use:   "web",
		Short: "Run clearhop server",
		Long: "Web runs the clearhop server with the map, the link calculator and the coverage planner. Without --listen, only this computer can use it. Many users can work at the same time: the settings and plans stay in the browser of each user.\n" +
			"The server has no passwords. Each person who can reach the address can use it, but nobody can change the terrain data.\n\n" +
			"At the first start it makes overviews of the installed tiles, in the directory \"overview\" of the data. It finds data that\n\"clearhop doctor\" installs at the same time.",
		Example: "clearhop web --open\nclearhop web --listen :8080          # for all computers in the network",
		Args:    cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if os.Getenv("GOGC") == "" {
				debug.SetGCPercent(50) // a fifth less memory for some percent of the speed
			}
			if err := os.MkdirAll(a.data, 0o755); err != nil {
				return err
			}
			st, err := ridgeline.Open(a.data, ridgeline.Options{MaxTiles: 12})
			if err != nil {
				return err
			}
			defer st.Close()
			s, err := web.New(st, web.Options{Version: programVersion(), Report: log.New(os.Stderr, "", log.LstdFlags).Printf})
			if err != nil {
				return err
			}
			l, err := net.Listen("tcp", listen)
			if err != nil {
				return err
			}
			defer l.Close()
			host, port, _ := net.SplitHostPort(l.Addr().String())
			if ip := net.ParseIP(host); ip == nil || ip.IsUnspecified() {
				host = "localhost"
			}
			url := "http://" + net.JoinHostPort(host, port)
			ids, err := st.List()
			if err != nil {
				return err
			}
			a.ui.bar(segment{"clearhop " + programVersion(), cWater}, segment{url, cGreen}, segment{plural(len(ids), "tile"), cDim})
			if len(ids) == 0 {
				fmt.Fprintln(os.Stderr, "There is no terrain data. Run \"clearhop doctor fetch AREA\" or \"clearhop doctor import FILE\".")
			}
			if open {
				if err := browse(url); err != nil {
					fmt.Fprintln(os.Stderr, "Cannot open a browser:", err)
				}
			}
			return s.Run(c.Context(), l)
		},
	}
	c.Flags().StringVarP(&listen, "listen", "l", "127.0.0.1:8080", "address and port of the server")
	c.Flags().BoolVar(&open, "open", false, "open the page in the browser")
	return c
}

// browse opens an address with the standard program of the system.
func browse(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	case "windows":
		return exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
	case "linux", "freebsd":
		return exec.Command("xdg-open", url).Start()
	}
	return errors.New("not possible on this system")
}
