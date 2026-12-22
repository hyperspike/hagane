package golang

import (
	"context"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/hyperspike/hagane/internal/codeboard/extract"
)

// The embedded standard library is from the Go minor version go.mod names;
// run `make stdlib` after changing it.
func TestStdlibMatchesGoMod(t *testing.T) {
	mod, err := os.ReadFile("../../../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	var want string
	for line := range strings.Lines(string(mod)) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "go "); ok {
			parts := strings.SplitN(v, ".", 3)
			want = "go" + parts[0] + "." + parts[1]
		}
	}
	got := StdlibVersion()
	if got != want && !strings.HasPrefix(got, want+".") && !strings.HasPrefix(got, want+"-") {
		t.Fatalf("embedded standard library is from %q, go.mod wants %s: run make stdlib", got, want)
	}
	index, err := stdlib()
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"fmt", "net/http", "crypto/tls", "iter", "database/sql"} {
		if index[p] == nil {
			t.Errorf("%s missing", p)
		}
	}
}

// Calls through standard library interfaces resolve: a type passed as an
// io.Writer has its Write method's callers, and signatures name standard
// library types.
func TestStdlibTypes(t *testing.T) {
	fsys := fstest.MapFS{
		"go.mod": {Data: []byte("module example.com/m\n")},
		"w.go": {Data: []byte(`package m

import (
	"fmt"
	"io"
	"time"
)

type sink struct{}

func (sink) Write(p []byte) (int, error) { return len(p), nil }

var Timeout = 3 * time.Second

func Use(w io.Writer) { fmt.Fprintln(w, "x") }

func Run() { Use(sink{}) }
`)},
	}
	files, warnings, err := Extractor{}.Extract(context.Background(), extract.Options{FS: fsys})
	if err != nil || len(warnings) > 0 {
		t.Fatalf("err %v, warnings %v", err, warnings)
	}
	var sig string
	for _, f := range files {
		for _, n := range f.Nodes {
			if n.Name == "Timeout" {
				sig = n.Signature
			}
		}
	}
	if sig != "var Timeout time.Duration" {
		t.Errorf("Timeout signature %q", sig)
	}
	found := false
	for _, f := range files {
		for _, e := range f.Edges {
			if e.Src == ".::Run" && e.Dst == ".::sink.Write" {
				found = true
			}
		}
	}
	if !found {
		t.Error("no edge from Run to sink.Write through io.Writer")
	}
}
