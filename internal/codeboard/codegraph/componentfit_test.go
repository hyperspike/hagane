package codegraph

import (
	"reflect"
	"testing"
)

func TestCompareComponents(t *testing.T) {
	rules := ParseRules("component core core/**\ncomponent web web/** api\ncomponent tiny tiny\n")
	g := ModuleGraph{Modules: []string{"core/a", "core/b", "core/c", "web/x", "api", "tiny", "loose"},
		Units: map[string]string{"core/a/a.go": "core/a", "core/b/b.go": "core/b", "core/c/c.go": "core/c", "web/x/x.go": "web/x"}}
	files := []FileCommunity{
		// core: 4 + 4 + 4 nodes in three communities, none half.
		{File: "core/a/a.go", Community: 1, Nodes: 4},
		{File: "core/b/b.go", Community: 2, Nodes: 4},
		{File: "core/c/c.go", Community: 3, Nodes: 4},
		// community 7: web 6, api (web too) 2, core none, tiny 4 (a file of a
		// non-Go module stands for itself).
		{File: "web/x/x.go", Community: 7, Nodes: 6},
		{File: "api", Community: 7, Nodes: 2},
		{File: "tiny", Community: 7, Nodes: 4},
		// Unmapped files are left out.
		{File: "loose", Community: 7, Nodes: 100},
	}
	splits, spreads := CompareComponents(rules, g, files)
	if want := []ComponentSplit{{Component: "core", Nodes: 12, Communities: 3, Top: 1, TopShare: 0.33}}; !reflect.DeepEqual(splits, want) {
		t.Errorf("splits %+v, want %+v", splits, want)
	}
	if want := []CommunitySpread{{Community: 7, Nodes: 12, Components: []ComponentShare{{"web", 0.67}, {"tiny", 0.33}}}}; !reflect.DeepEqual(spreads, want) {
		t.Errorf("spreads %+v, want %+v", spreads, want)
	}
	if s, c := CompareComponents(ParseRules("forbid a -> b\n"), g, files); s != nil || c != nil {
		t.Errorf("without components: %v %v", s, c)
	}
}
