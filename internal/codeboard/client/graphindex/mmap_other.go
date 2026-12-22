//go:build !linux && !darwin

package graphindex

func mapFile(path string) ([]byte, func() error, error) { return readFile(path) }
