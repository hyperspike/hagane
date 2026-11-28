// Package migrations embeds the SQL migrations applied by goose.
package migrations

import (
	"embed"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
)

//go:embed *.sql
var FS embed.FS

// Latest is the highest migration version embedded (the number before the
// first underscore of each file name, as goose reads it).
func Latest() (int64, error) {
	return latest(FS)
}

func latest(fsys fs.FS) (int64, error) {
	names, err := fs.Glob(fsys, "*.sql")
	if err != nil {
		return 0, err
	}
	var top int64
	for _, name := range names {
		prefix, _, ok := strings.Cut(name, "_")
		if !ok {
			return 0, fmt.Errorf("migration %s: name has no version prefix", name)
		}
		v, err := strconv.ParseInt(prefix, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("migration %s: version %q: %w", name, prefix, err)
		}
		top = max(top, v)
	}
	if top == 0 {
		return 0, fmt.Errorf("no migrations embedded")
	}
	return top, nil
}
