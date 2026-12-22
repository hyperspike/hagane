// Command stdlib-import-count counts the file-level standard library imports
// of the Go files under a directory (default .), for the "Standard library
// imports" question in docs/decisions/code-graph-rules.md: how many import
// edges recording them would add. It prints totals, then the packages by
// how many files import them.
package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

func main() {
	root := "."
	if len(os.Args) > 1 {
		root = os.Args[1]
	}
	var files, tests, edges, testEdges int
	byPkg := map[string]int{}
	// #nosec G703 -- a measurement script walks the directory it is given.
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); p != root && (strings.HasPrefix(n, ".") || n == "testdata" || n == "vendor" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.ImportsOnly)
		if err != nil {
			return nil
		}
		test := strings.HasSuffix(p, "_test.go")
		files++
		if test {
			tests++
		}
		for _, imp := range f.Imports {
			ip, _ := strconv.Unquote(imp.Path.Value)
			if first, _, _ := strings.Cut(ip, "/"); strings.Contains(first, ".") || ip == "C" {
				continue
			}
			edges++
			if test {
				testEdges++
			}
			byPkg[ip]++
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("files %d (tests %d), stdlib import edges %d (from tests %d), packages %d\n", files, tests, edges, testEdges, len(byPkg))
	pkgs := make([]string, 0, len(byPkg))
	for p := range byPkg {
		pkgs = append(pkgs, p)
	}
	sort.Slice(pkgs, func(i, j int) bool { return byPkg[pkgs[i]] > byPkg[pkgs[j]] || byPkg[pkgs[i]] == byPkg[pkgs[j]] && pkgs[i] < pkgs[j] })
	for _, p := range pkgs {
		fmt.Printf("%6d %s\n", byPkg[p], p)
	}
}
