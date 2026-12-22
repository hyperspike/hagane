package graphindex

import "os"

// readFile reads the whole snapshot into memory: the fallback where it
// cannot be mapped.
func readFile(path string) ([]byte, func() error, error) {
	b, err := os.ReadFile(path) // #nosec G304 -- a snapshot in the user's own cache directory
	if err != nil {
		return nil, nil, err
	}
	return b, func() error { return nil }, nil
}
