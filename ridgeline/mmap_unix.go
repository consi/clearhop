//go:build unix

package ridgeline

import (
	"os"
	"syscall"
)

// MapFile maps a file into memory for reading. Call the returned function to release it.
func MapFile(path string) ([]byte, func() error, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if st.Size() < headerFixed || st.Size() > 1<<31 {
		return nil, nil, corrupt("%s is %d bytes", path, st.Size())
	}
	d, err := syscall.Mmap(int(f.Fd()), 0, int(st.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return nil, nil, err
	}
	return d, func() error { return syscall.Munmap(d) }, nil
}
