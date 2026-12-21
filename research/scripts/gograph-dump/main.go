// Command gograph-dump writes the Go extractor's nodes, edges and refs for
// a directory as sorted lines, to compare two versions of the extractor
// (for example with and without the standard library's types).
//
//	go run ./research/scripts/gograph-dump DIR > out.txt
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"slices"

	"vouchersecurity.com/codeboard/internal/extract"
	"vouchersecurity.com/codeboard/internal/extract/golang"
)

func main() {
	files, refs, warnings, err := golang.Extractor{}.ExtractRefs(context.Background(), extract.Options{Root: os.Args[1]})
	if err != nil {
		log.Fatal(err)
	}
	var lines []string
	for _, f := range files {
		for _, n := range f.Nodes {
			lines = append(lines, fmt.Sprintf("N %s %+v", f.Path, n))
		}
		for _, e := range f.Edges {
			lines = append(lines, fmt.Sprintf("E %s %+v", f.Path, e))
		}
	}
	for _, r := range refs {
		lines = append(lines, fmt.Sprintf("R %+v", r))
	}
	slices.Sort(lines)
	for _, l := range lines {
		fmt.Println(l)
	}
	fmt.Fprintf(os.Stderr, "%d lines, %d warnings\n", len(lines), len(warnings))
}
