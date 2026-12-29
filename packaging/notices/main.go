// Notices writes the licences of all libraries in the program to the standard output, see "mise run notices".
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var name = regexp.MustCompile(`(?i)^(licen[sc]e|copying|notice)`)

func show(title, dir string) {
	l, err := os.ReadDir(dir)
	if err != nil {
		log.Fatal(err)
	}
	n := 0
	for _, f := range l {
		if f.IsDir() || !name.MatchString(f.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%s\n\n%s\n\n----------------------------------------\n\n", title, strings.TrimSpace(strings.ReplaceAll(string(b), "\r", "")))
		n++
	}
	if n == 0 {
		log.Fatal("no licence in ", dir)
	}
}

func main() {
	log.SetFlags(0)
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Print("Clearhop contains these libraries and this font.\n\n")
	dir := strings.TrimSpace(string(root))
	if _, err := os.Stat(filepath.Join(dir, "LICENSE")); err != nil {
		dir = filepath.Dir(dir) // Homebrew
	}
	show("The Go standard library", dir)
	seen := map[string]bool{}
	for _, system := range []string{"linux", "darwin", "windows"} { // each system needs other libraries
		c := exec.Command("go", "list", "-deps", "-json=Module", "./cmd/clearhop")
		c.Env, c.Stderr = append(os.Environ(), "GOOS="+system, "GOARCH=amd64"), os.Stderr
		out, err := c.StdoutPipe()
		if err != nil {
			log.Fatal(err)
		}
		if err := c.Start(); err != nil {
			log.Fatal(err)
		}
		for d := json.NewDecoder(out); ; {
			var p struct {
				Module *struct {
					Path, Version, Dir string
					Main               bool
				}
			}
			if err := d.Decode(&p); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				log.Fatal(err)
			}
			if m := p.Module; m != nil && !m.Main && !seen[m.Path] {
				seen[m.Path] = true
				show(m.Path+" "+m.Version, m.Dir)
			}
		}
		if err := c.Wait(); err != nil {
			log.Fatal(err)
		}
	}
	show("solid-js", "web/ui/node_modules/solid-js")
	show("Overpass, the font", "web/ui/node_modules/@fontsource-variable/overpass")
}
