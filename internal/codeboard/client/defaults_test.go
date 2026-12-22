package client

import (
	"reflect"
	"testing"
)

func TestFillDefaultsNest(t *testing.T) {
	d := map[string]string{"scope": "lan/default", "repo": "codeboard", "ref": "main"}
	props := map[string]bool{"scope": true, "project": true, "repo": true, "ref": true, "query": true}
	for _, tc := range []struct {
		name string
		args map[string]any
		want map[string]any
	}{
		{"all defaulted", map[string]any{},
			map[string]any{"scope": "lan/default", "repo": "codeboard", "ref": "main"}},
		{"other repo keeps its own ref", map[string]any{"repo": "owncast"},
			map[string]any{"scope": "lan/default", "repo": "owncast"}},
		{"default repo named explicitly", map[string]any{"repo": "codeboard"},
			map[string]any{"scope": "lan/default", "repo": "codeboard", "ref": "main"}},
		{"other scope gets no repo", map[string]any{"scope": "acme/web"},
			map[string]any{"scope": "acme/web"}},
		{"project alias for another scope", map[string]any{"project": "acme/web"},
			map[string]any{"project": "acme/web"}},
		{"explicit ref kept", map[string]any{"ref": "dev"},
			map[string]any{"scope": "lan/default", "repo": "codeboard", "ref": "dev"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fillDefaults(tc.args, d, props)
			if !reflect.DeepEqual(tc.args, tc.want) {
				t.Fatalf("got %v, want %v", tc.args, tc.want)
			}
		})
	}
}

func TestFillDefaultsOnlyDeclared(t *testing.T) {
	args := map[string]any{}
	fillDefaults(args, map[string]string{"scope": "s", "repo": "r", "ref": "main"}, map[string]bool{"scope": true})
	if want := map[string]any{"scope": "s"}; !reflect.DeepEqual(args, want) {
		t.Fatalf("got %v, want %v", args, want)
	}
}
