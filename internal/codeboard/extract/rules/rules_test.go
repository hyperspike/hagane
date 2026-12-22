package rules

import (
	"context"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

func TestExtract(t *testing.T) {
	text := "# rules\n\nforbid a -> b   # why\n" + "acyclic x\r\n" + "\n\n\n\n\n" + "allow b <- a\n"
	fsys := fstest.MapFS{codegraph.RulesPath: {Data: []byte(text)}}
	files, warnings, err := Extractor{}.Extract(context.Background(), extract.Options{FS: fsys})
	if err != nil || len(warnings) > 0 || len(files) != 1 {
		t.Fatalf("files %v, warnings %v, err %v", files, warnings, err)
	}
	f := files[0]
	if f.Path != codegraph.RulesPath || f.Language != codegraph.RulesLanguage {
		t.Errorf("file %s (%s)", f.Path, f.Language)
	}
	var keys []string
	for _, n := range f.Nodes {
		keys = append(keys, n.Key)
	}
	want := []string{codegraph.RulesPath, codegraph.RulesPath + "::L10", codegraph.RulesPath + "::L3", codegraph.RulesPath + "::L4"}
	if len(keys) != len(want) {
		t.Fatalf("keys %v, want %v", keys, want)
	}
	for i := range want {
		if keys[i] != want[i] {
			t.Fatalf("keys %v, want %v (sorted as text)", keys, want)
		}
	}
	rs := codegraph.RulesFromFiles(files)
	if len(rs) != 3 || rs[0].Line != 3 || rs[0].Reason != "why" || rs[1].Text != "acyclic x" || rs[2].Line != 10 {
		t.Errorf("rules %+v", rs)
	}
	if len(f.Edges) != 3 {
		t.Errorf("edges %+v: want the file to contain each rule", f.Edges)
	}
}

func TestExtractAbsentOrExcluded(t *testing.T) {
	files, _, err := Extractor{}.Extract(context.Background(), extract.Options{FS: fstest.MapFS{}})
	if err != nil || len(files) != 0 {
		t.Errorf("no rules file: files %v, err %v", files, err)
	}
	fsys := fstest.MapFS{codegraph.RulesPath: {Data: []byte("acyclic x\n")}}
	files, _, err = Extractor{}.Extract(context.Background(), extract.Options{FS: fsys, Include: func(string) bool { return false }})
	if err != nil || len(files) != 0 {
		t.Errorf("excluded rules file: files %v, err %v", files, err)
	}
	files, warnings, _ := Extractor{}.Extract(context.Background(), extract.Options{FS: fstest.MapFS{codegraph.RulesPath: {Data: []byte{0xff, 0xfe}}}})
	if len(files) != 0 || len(warnings) != 1 {
		t.Errorf("invalid UTF-8: files %v, warnings %v", files, warnings)
	}
}
