package codegraph

import (
	"slices"
	"strconv"
	"testing"
)

func TestFindCycles(t *testing.T) {
	e := func(from, to, file string, line int) importEdge { return importEdge{from, to, file, line} }
	cycles := findCycles([]importEdge{
		e("a", "b", "a.py", 3),
		e("b", "c", "b.py", 1),
		e("c", "a", "c.py", 9),
		e("c", "a", "c.py", 2), // a second import of the same module: the earlier line stands
		e("b", "a", "b.py", 5), // a shorter loop a -> b -> a
		e("d", "e", "d.py", 1),
		e("e", "d", "e.py", 1),
		e("f", "a", "f.py", 1), // imports into a cycle, not part of it
		e("g", "h", "g.py", 1),
	})
	if len(cycles) != 2 {
		t.Fatalf("cycles: %+v", cycles)
	}
	abc, de := cycles[0], cycles[1]
	if !slices.Equal(abc.Members, []string{"a", "b", "c"}) || abc.Size != 3 || !slices.Equal(de.Members, []string{"d", "e"}) {
		t.Fatalf("members: %v %v", abc.Members, de.Members)
	}
	// The shortest loop from the first member: a -> b -> a.
	if len(abc.Path) != 2 || abc.Path[0] != (CycleHop{From: "a", To: "b", File: "a.py", Line: 3}) ||
		abc.Path[1] != (CycleHop{From: "b", To: "a", File: "b.py", Line: 5}) {
		t.Fatalf("path: %+v", abc.Path)
	}
	// Deterministic whatever the input order.
	again := findCycles([]importEdge{e("e", "d", "e.py", 1), e("d", "e", "d.py", 1)})
	if len(again) != 1 || !slices.Equal(again[0].Members, []string{"d", "e"}) || again[0].Path[0].From != "d" {
		t.Fatalf("again: %+v", again)
	}
	if got := findCycles(nil); len(got) != 0 {
		t.Fatalf("no edges: %+v", got)
	}
}

func TestFindCyclesLongChainDoesNotRecurse(t *testing.T) {
	// A 100,000-module chain closed into one loop.
	var edges []importEdge
	const n = 100000
	name := func(i int) string { return "m" + strconv.Itoa(i) }
	for i := range n {
		edges = append(edges, importEdge{from: name(i), to: name((i + 1) % n)})
	}
	cycles := findCycles(edges)
	if len(cycles) != 1 || cycles[0].Size != n || len(cycles[0].Path) != n {
		t.Fatalf("got %d cycles, size %d, path %d", len(cycles), cycles[0].Size, len(cycles[0].Path))
	}
}
