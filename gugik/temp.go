package gugik

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// tempAge is the age from which a temporary file is a rest of a process that was killed. A write needs only seconds.
const tempAge = time.Hour

// cleanTemp deletes the old temporary files of ridgeline.WriteFileAtomic in a data directory or a cache directory. It is only
// for order, so an error is not important.
func cleanTemp(dir string) {
	for _, sub := range []string{"", "base/*", "work", "cache", "cache/work"} {
		l, _ := filepath.Glob(filepath.Join(globQuote(dir), sub, ".tmp-*"))
		for _, p := range l {
			if strings.Trim(strings.TrimPrefix(filepath.Base(p), ".tmp-"), "0123456789") == "" && Old(p) {
				os.Remove(p)
			}
		}
	}
}

// Old reports whether a path is a normal file that is so old that no process writes to it any more.
func Old(path string) bool {
	i, err := os.Lstat(path)
	return err == nil && i.Mode().IsRegular() && time.Since(i.ModTime()) > tempAge
}

// globQuote makes a path safe for a pattern.
func globQuote(s string) string {
	if os.PathSeparator == '\\' { // no quotes are possible there
		return s
	}
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`).Replace(s)
}
