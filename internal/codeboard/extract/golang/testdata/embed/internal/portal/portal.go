// Package portal serves pages from embedded files.
package portal

import "embed"

// Assets are the templates and static files.
//
//go:embed templates/*.html static
var assets embed.FS

//go:embed "hello world.txt"
var greeting string

var (
	// UI is the Vite build of web/.
	//
	//go:embed all:dist
	ui embed.FS
)

// Files reports what is embedded.
func Files() (embed.FS, string, embed.FS) { return assets, greeting, ui }
