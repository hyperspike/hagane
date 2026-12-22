// Package svc serves requests. See docs/arch.md and ../docs/flow.drawio.
package svc

// Store saves rows; the design is in docs/arch.md#storage.
func Store() {
	s := "docs/arch.md is a string, not a comment"
	_ = s // and/or TCP/IP, read/write, internal/nothing: no file
}

/* Block comment naming README.md. */
func Other() {}

// Keys names nodes by key: `py/tool.py::run`, docs/arch.md::storage, and
// (`docs/flow.drawio::nowhere`), which is no node, so no edge, not even to
// its file. tool.py::run has no directory and names nothing.
func Keys() {}
