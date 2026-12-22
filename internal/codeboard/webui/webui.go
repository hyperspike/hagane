//go:build webui

package webui

import (
	"embed"
	"io/fs"
)

// dist is the Vite build of web/ (make build-ui).
//
//go:embed all:dist
var dist embed.FS

// Built reports whether the binary carries the built UI.
const Built = true

// FS returns the built UI: index.html at the root and hashed files under
// assets/.
func FS() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
