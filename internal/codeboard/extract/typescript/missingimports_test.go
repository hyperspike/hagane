package typescript

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// Relative code imports that match no file are counted on the file node;
// package imports, assets and resolved imports are not.
func TestMissingRelativeImports(t *testing.T) {
	root := t.TempDir()
	write := func(rel, text string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("src/util.ts", "export function helper() { return 1 }\n")
	write("src/main.ts", `import React from "react"
import { helper } from "./util"
import { gone } from "./gone"
import "./styles.css"
import logo from "../assets/logo.svg"
export { x } from "./also-gone"
const lazy = () => import("./lazy-gone")
import type { T } from "./types-gone"
`)
	write("src/clean.ts", "import { helper } from './util'\nimport lodash from 'lodash'\n")
	g := extracttest.Run(t, Extractor{}, root)
	if got := g.Nodes["src/main.ts"].Attrs[codegraph.AttrUnresolvedImports]; got != 4 {
		t.Errorf("src/main.ts unresolved_imports = %v, want 4 (gone, also-gone, lazy-gone, types-gone)", got)
	}
	if got, ok := g.Nodes["src/clean.ts"].Attrs[codegraph.AttrUnresolvedImports]; ok {
		t.Errorf("src/clean.ts unresolved_imports = %v, want none", got)
	}
}
