package rust

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract/extracttest"
)

// The file node lists uses of std, core and alloc as crate/module; a
// workspace crate named core is not the standard library.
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
	write("Cargo.toml", "[workspace]\nmembers = [\"app\", \"core\"]\n")
	write("app/Cargo.toml", "[package]\nname = \"app\"\nversion = \"0.1.0\"\n[dependencies]\ncore = { path = \"../core\" }\nserde = \"1\"\n")
	write("core/Cargo.toml", "[package]\nname = \"core\"\nversion = \"0.1.0\"\n")
	write("core/src/lib.rs", "pub fn f() {}\n")
	write("app/src/lib.rs", `use std::process::Command;
use std::{fs, io::{self, Write}};
use alloc::vec::Vec;
use core::f;
use serde::Serialize;
use std::process;
pub fn run() { let _ = Command::new("ls"); f(); }
`)
	g := extracttest.Run(t, Extractor{}, root)
	got, _ := g.Nodes["app/src/lib.rs"].Attrs[codegraph.AttrStdImports].([]string)
	if want := []string{"std/process:1", "std/fs:2", "std/io:2", "alloc/vec:3"}; !slices.Equal(got, want) {
		t.Errorf("std_imports = %v, want %v", g.Nodes["app/src/lib.rs"].Attrs[codegraph.AttrStdImports], want)
	}
}
