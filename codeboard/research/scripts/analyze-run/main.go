// Command analyze-run runs the client's Go analysis on a directory and
// prints its findings, warnings by kind and duration, to measure analyser
// changes on real repositories.
//
//	go run ./research/scripts/analyze-run [-modcache DIR] [-all] DIR
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"strings"

	"vouchersecurity.com/codeboard/internal/analyze"
	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/extract"
)

func main() {
	modCache := flag.String("modcache", "", "Go module cache for third-party types")
	all := flag.Bool("all", false, "run every tool (Go, source and graph rules) on the committed HEAD")
	flag.Parse()
	if *all {
		repo, err := client.OpenRepo(flag.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		head, err := repo.Head()
		if err != nil {
			log.Fatal(err)
		}
		res, err := client.AnalyzeCommit(context.Background(), repo, head.Commit, *modCache, nil)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("%d packages, %d files, %s\n", res.Packages, res.Files, res.Duration)
		for _, r := range res.Runs {
			fmt.Printf("%s: %d findings\n", r.Tool, len(r.Findings))
			for _, f := range r.Findings {
				fmt.Printf("  %s:%d %s %s suppressed=%v\n", f.Path, f.StartLine, f.RuleID, f.Message, f.Suppressed)
			}
		}
		return
	}
	res, err := analyze.Go(context.Background(), extract.Options{Root: flag.Arg(0)}, analyze.Options{ModCache: *modCache})
	if err != nil {
		log.Fatal(err)
	}
	byKind := map[string]int{}
	for _, w := range res.Warnings {
		k := "other"
		if i := strings.Index(w, "analyser "); i >= 0 {
			k = strings.Fields(w[i:])[1]
		} else if strings.Contains(w, "dependency packages") || strings.HasPrefix(w, "module ") {
			fmt.Println("warning:", w)
			continue
		}
		byKind[k]++
		if k == "buildssa" {
			fmt.Println("  ", w)
		}
	}
	fmt.Printf("%d packages, %d findings, %s, failures %v\n", res.Packages, len(res.Run.Findings), res.Duration, byKind)
	for _, f := range res.Run.Findings {
		fmt.Printf("  %s:%d %s %s suppressed=%v\n", f.Path, f.StartLine, f.RuleID, f.Message, f.Suppressed)
	}
}
