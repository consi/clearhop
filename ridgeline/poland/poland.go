// Package poland contains Ridgeline files with the administrative boundaries of Poland.
//
// Source: Państwowy Rejestr Granic, the state register of boundaries (GUGiK).
package poland

import (
	_ "embed"
	"sync"

	"github.com/consi/clearhop/ridgeline"
)

//go:embed borders.lpb
var bordersFile []byte

// Files returns the files by name, for a new store. The caller must not change the bytes.
func Files() map[string][]byte {
	return map[string][]byte{ridgeline.BordersFile: bordersFile}
}

// Borders returns the decoded boundaries. The first call decodes them, and all calls return the same value.
var Borders = sync.OnceValues(func() (*ridgeline.Borders, error) { return ridgeline.ParseBorders(bordersFile) })
