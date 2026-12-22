package client

import (
	"context"
	"fmt"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/extract"
	"github.com/hyperspike/hagane/internal/codeboard/extract/languages"
)

// RulesCheck is the result of checking a tree's architecture rules
// locally, without the server: what graph_rules would say once the tree is
// synced (docs/decisions/code-graph-rules.md).
type RulesCheck struct {
	// Tree is "working tree" or the commit checked.
	Tree string `json:"tree"`
	// Baseline is the commit whose violations already exist, when given.
	Baseline string                 `json:"baseline,omitempty"`
	Summary  codegraph.RuleSummary  `json:"summary"`
	Rules    []codegraph.RuleResult `json:"rules"`
	// Unmapped lists modules no declared component holds.
	Unmapped []string `json:"unmapped,omitempty"`
	// PatternWarnings are std: patterns that name nothing in the standard
	// library (StdPatternWarnings).
	PatternWarnings []string `json:"pattern_warnings,omitempty"`
	Warnings        []string `json:"warnings,omitempty"`
}

// RulesOptions say what to check.
type RulesOptions struct {
	// Rev, when set, checks that commit (a branch, tag or hash) instead of
	// the working tree.
	Rev string
	// Baseline, when set, is a revision whose violations count as existing.
	// The rules are always the checked tree's.
	Baseline string
	// Limit bounds the violations listed per rule; 0 lists all.
	Limit int
	// Extractors replace languages.All (tests).
	Extractors []extract.Extractor
}

// CheckRules extracts the tree (and the baseline's), then checks the
// tree's rules against both.
func (r *Repo) CheckRules(ctx context.Context, o RulesOptions) (RulesCheck, error) {
	out := RulesCheck{Tree: "working tree"}
	var opts extract.Options
	if o.Rev != "" {
		c, err := r.ResolveCommit(o.Rev)
		if err != nil {
			return out, err
		}
		fsys, err := r.TreeFS(c)
		if err != nil {
			return out, err
		}
		out.Tree, opts = c, extract.Options{Root: r.Root, FS: fsys}
	} else {
		ignored, err := r.Ignored(r.Root)
		if err != nil {
			return out, err
		}
		opts = extract.Options{Root: r.Root, Include: func(rel string) bool { return !ignored(rel) }}
	}
	files, warnings, err := r.extractFor(ctx, opts, o.Extractors)
	if err != nil {
		return out, err
	}
	out.Warnings = warnings
	rules := codegraph.RulesFromFiles(files)
	var baseline map[string]bool
	if o.Baseline != "" {
		c, err := r.ResolveCommit(o.Baseline)
		if err != nil {
			return out, fmt.Errorf("baseline: %w", err)
		}
		fsys, err := r.TreeFS(c)
		if err != nil {
			return out, err
		}
		bfiles, _, err := r.extractFor(ctx, extract.Options{Root: r.Root, FS: fsys}, o.Extractors)
		if err != nil {
			return out, fmt.Errorf("baseline: %w", err)
		}
		out.Baseline = c
		baseline = codegraph.ViolationKeys(rules, codegraph.ModuleGraphFromFiles(bfiles))
	}
	mg := codegraph.ModuleGraphFromFiles(files)
	out.Rules = codegraph.CheckRules(rules, mg, baseline, o.Limit)
	out.Unmapped = codegraph.Unmapped(rules, mg)
	out.PatternWarnings = StdPatternWarnings(rules)
	if out.Rules == nil {
		out.Rules = []codegraph.RuleResult{}
	}
	out.Summary = codegraph.Summarize(out.Rules)
	return out, nil
}

func (r *Repo) extractFor(ctx context.Context, opts extract.Options, xs []extract.Extractor) ([]codegraph.File, []string, error) {
	if len(xs) == 0 {
		xs = languages.All()
	}
	res, err := extract.Extract(ctx, opts, xs...)
	if err != nil {
		return nil, nil, err
	}
	return res.Files, res.Warnings, nil
}

// ResolveCommit resolves a branch, tag, remote branch or (abbreviated)
// hash to a commit hash.
func (r *Repo) ResolveCommit(rev string) (string, error) {
	rev = strings.TrimSpace(rev)
	if rev == "" {
		return "", fmt.Errorf("empty revision")
	}
	h, err := r.git().ResolveRevision(plumbing.Revision(rev))
	if err != nil {
		return "", fmt.Errorf("resolve %q: %w", rev, err)
	}
	return h.String(), nil
}
