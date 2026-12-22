package security

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/plumbing/transport/file"

	// Installs the in-process file:// transport.
	_ "github.com/hyperspike/hagane/internal/codeboard/client"
)

// processStarters are the calls that run a program without os/exec.
var processStarters = map[string]map[string]bool{
	"os":                    {"StartProcess": true},
	"syscall":               {"Exec": true, "ForkExec": true, "StartProcess": true},
	"golang.org/x/sys/unix": {"Exec": true},
}

// mayStartProcesses are the only places allowed to run a program: the
// client shim, which starts this user's own codeboard binary (the client
// daemon, or `codeboard client run` as its fallback) and never git
// (docs/decisions/git-library.md, "Enforcement";
// docs/decisions/client-daemon.md).
var mayStartProcesses = []string{
	filepath.Join("cmd", "codeboard-shim") + string(filepath.Separator),
	filepath.Join("internal", "codeboard", "shim") + string(filepath.Separator),
}

// TestNoProcessExecution enforces that the service never runs another
// program (in particular a git binary): no non-test package of Codeboard's
// imports os/exec or execabs, or calls a process-starting function, except
// the client shim's own directories.
func TestNoProcessExecution(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..")
	forbidden := map[string]bool{"os/exec": true, "golang.org/x/sys/execabs": true}
	checked, exempt := 0, 0
	for _, dir := range []string{filepath.Join("cmd", "codeboard"), filepath.Join("cmd", "codeboard-shim"), filepath.Join("internal", "codeboard")} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			for _, p := range mayStartProcesses {
				if strings.HasPrefix(rel, p) {
					exempt++
					return nil
				}
			}
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			checked++
			names := map[string]string{} // local name: import path
			for _, imp := range f.Imports {
				p, _ := strconv.Unquote(imp.Path.Value)
				if forbidden[p] {
					t.Errorf("%s imports %s; the service must not execute programs", rel, p)
				}
				name := p[strings.LastIndex(p, "/")+1:]
				if imp.Name != nil {
					name = imp.Name.Name
				}
				names[name] = p
			}
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && processStarters[names[id.Name]][sel.Sel.Name] {
					t.Errorf("%s calls %s.%s; the service must not execute programs", rel, names[id.Name], sel.Sel.Name)
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if checked < 50 {
		t.Fatalf("only %d files checked; wrong root?", checked)
	}
	if exempt == 0 {
		t.Fatal("the shim's exemption matched no file; update mayStartProcesses")
	}
}

// TestFileTransportIsInProcess guards the one place go-git would execute
// git-upload-pack/git-receive-pack: the file:// transport.
func TestFileTransportIsInProcess(t *testing.T) {
	if client.Protocols["file"] == file.DefaultClient {
		t.Fatal("file:// still uses go-git's exec-based client")
	}
}
