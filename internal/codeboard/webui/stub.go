//go:build !webui

package webui

import (
	"io/fs"
	"testing/fstest"
)

// Built reports whether the binary carries the built UI. Without the webui
// build tag it does not, so plain go build, go test and go vet never need
// Node.
const Built = false

const stubIndex = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<base href="/__CODEBOARD_BASE__/">
<title>Codeboard</title>
<link rel="stylesheet" href="static/portal.css">
</head>
<body>
<main id="main">
<h1>The web UI is not built</h1>
<p>This Codeboard binary was built without the portal's web UI. Build it with <code>make build-ui build</code>, or use the container image, which includes it. The API under <code>api/v1</code> and sign-in still work.</p>
</main>
</body>
</html>
`

// FS returns a one-page stand-in for the UI.
func FS() fs.FS {
	return fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte(stubIndex)}}
}
