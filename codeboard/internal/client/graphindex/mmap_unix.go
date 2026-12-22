//go:build linux || darwin

package graphindex

import (
	"os"
	"syscall"
)

// mapFile maps path read-only, falling back to reading it where mapping
// fails. The snapshot is never modified once written, so the mapping
// cannot change under the reader (truncating a mapped file would raise
// SIGBUS; nothing truncates these).
func mapFile(path string) ([]byte, func() error, error) {
	f, err := os.Open(path) // #nosec G304 -- a snapshot in the user's own cache directory
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if fi.Size() == 0 || fi.Size() != int64(int(fi.Size())) {
		return readFile(path)
	}
	data, err := syscall.Mmap(int(f.Fd()), 0, int(fi.Size()), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return readFile(path)
	}
	return data, func() error { return syscall.Munmap(data) }, nil
}
