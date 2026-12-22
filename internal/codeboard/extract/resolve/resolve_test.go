package resolve

import (
	"fmt"
	"testing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// TestUnlinkedCalls: a call on an unknown receiver whose method name more
// than maxAmbiguous declarations share gets no edge, and is recorded on
// each of them (unlinked_calls) and on the calling file
// (unresolved_calls); one with few candidates is linked as before.
func TestUnlinkedCalls(t *testing.T) {
	var mods []*Module
	for i := range maxAmbiguous + 1 {
		path := fmt.Sprintf("k%d.py", i)
		cls := &Def{Key: path + "::K", Kind: "class", Name: "K", StartLine: 1, EndLine: 3}
		add := &Def{Key: path + "::K.add", Kind: "method", Name: "add", Parent: cls, StartLine: 2, EndLine: 2}
		mods = append(mods, &Module{Path: path, Language: "python", Lines: 3, Defs: []*Def{cls, add}})
	}
	one := &Def{Key: "solo.py::S", Kind: "class", Name: "S", StartLine: 1, EndLine: 2}
	mods = append(mods, &Module{Path: "solo.py", Language: "python", Lines: 2,
		Defs: []*Def{one, {Key: "solo.py::S.only", Kind: "method", Name: "only", Parent: one, StartLine: 2, EndLine: 2}}})
	caller := &Def{Key: "main.py::run", Kind: "function", Name: "run", StartLine: 1, EndLine: 3}
	caller.AddUse(Use{Path: []string{"obj", "add"}, Line: 2, Call: true})
	caller.AddUse(Use{Path: []string{"obj", "only"}, Line: 3, Call: true})
	mods = append(mods, &Module{Path: "main.py", Language: "python", Lines: 3, Defs: []*Def{caller}})

	files, _ := Resolve(mods)
	attr := func(key, name string) any {
		for _, f := range files {
			for _, n := range f.Nodes {
				if n.Key == key {
					return n.Attrs[name]
				}
			}
		}
		t.Fatalf("no node %s", key)
		return nil
	}
	for i := range maxAmbiguous + 1 {
		if got := attr(fmt.Sprintf("k%d.py::K.add", i), codegraph.AttrUnlinkedCalls); got != 1 {
			t.Errorf("k%d.py::K.add unlinked_calls = %v, want 1", i, got)
		}
	}
	if got := attr("main.py", codegraph.AttrUnresolvedCalls); got != 1 {
		t.Errorf("main.py unresolved_calls = %v, want 1", got)
	}
	if got := attr("solo.py::S.only", codegraph.AttrUnlinkedCalls); got != nil {
		t.Errorf("a linked method has unlinked_calls %v", got)
	}
	var calls []string
	for _, f := range files {
		for _, e := range f.Edges {
			if e.Src == "main.py::run" && e.Kind == "calls" {
				calls = append(calls, e.Dst)
			}
		}
	}
	if len(calls) != 1 || calls[0] != "solo.py::S.only" {
		t.Errorf("calls %v: want only the unique method linked", calls)
	}
	// The file node's attrs are its own: a declaration's are not touched.
	if got := attr("main.py::run", codegraph.AttrUnresolvedCalls); got != nil {
		t.Errorf("main.py::run unresolved_calls = %v", got)
	}
}
