//go:build !unix

package ridgeline

import "os"

// MapFile maps a file into memory for reading. Call the returned function to release it.
func MapFile(path string) ([]byte, func() error, error) {
	d, err := os.ReadFile(path)
	return d, func() error { return nil }, err
}
