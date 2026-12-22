package python

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// The file node lists standard library imports, as slash paths, once
// each; dependencies, repository modules (even one named like a standard
// module) and declarations get none.
func TestStdImports(t *testing.T) {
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
	write("app/__init__.py", "")
	write("app/logging.py", "def log():\n    pass\n")
	write("app/main.py", `import os.path
import subprocess as sp
from subprocess import run
import requests
from app import logging

def go():
    import xml.etree.ElementTree
    return sp, run
`)
	g := extracttest.Run(t, Extractor{}, root)
	got, _ := g.Nodes["app/main.py"].Attrs[codegraph.AttrStdImports].([]string)
	if want := []string{"os/path:1", "subprocess:2", "xml/etree/ElementTree:8"}; !slices.Equal(got, want) {
		t.Errorf("std_imports = %v, want %v", g.Nodes["app/main.py"].Attrs[codegraph.AttrStdImports], want)
	}
	if v, ok := g.Nodes["app/main.py::go"].Attrs[codegraph.AttrStdImports]; ok {
		t.Errorf("a declaration has std_imports %v", v)
	}
}
