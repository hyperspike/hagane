package client

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// SyncRequest is a codeboard_sync call.
type SyncRequest struct {
	Path  string `json:"path,omitempty" jsonschema:"a directory in a local git repository to sync, absolute or relative to this worktree (default: this worktree)"`
	Repo  string `json:"repo,omitempty" jsonschema:"repository name on the server (default: this session's for this worktree, else the repository directory's name)"`
	Scope string `json:"scope,omitempty" jsonschema:"scope that owns the repository's graph (default: this session's)"`
	Force bool   `json:"force,omitempty" jsonschema:"re-extract and send the whole commit even if the server already has it, and re-check which source files the server lacks"`
}

// SyncReport is codeboard_sync's result.
type SyncReport struct {
	Path    string  `json:"path"`
	Scope   string  `json:"scope"`
	Repo    string  `json:"repo"`
	Outcome Outcome `json:"outcome"`
}

// OpenSyncerFunc opens a one-off Syncer for the repository containing dir,
// with scope and repo overriding the session's when set.
type OpenSyncerFunc func(dir, scope, repo string) (*Syncer, error)

const syncToolDescription = "Sync a local git repository's checked-out commit to the shared code graph now, and upload " +
	"its source when the scope keeps source. Default: this worktree, through its watcher. path syncs another local " +
	"repository (its committed files only) under its directory's name, or repo. force sends the whole commit again " +
	"even when the server already has it, for example after an extractor change; it never overwrites a newer or " +
	"diverged graph. Large repositories take minutes. The result names the ref to pass to the graph tools."

func registerSyncTool(local *mcp.Server, o ProxyOptions) {
	mcp.AddTool(local, &mcp.Tool{Name: "codeboard_sync", Description: syncToolDescription,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: ptr(false)}},
		func(ctx context.Context, _ *mcp.CallToolRequest, in SyncRequest) (*mcp.CallToolResult, any, error) {
			s, err := syncerFor(o, in)
			if err != nil {
				return toolError("invalid_argument", err.Error()), nil, nil
			}
			out, err := s.SyncWith(ctx, SyncOptions{Force: in.Force})
			if err != nil {
				out.Action, out.Reason = "failed", err.Error()
			}
			rep := SyncReport{Path: s.Repo.Root, Scope: s.Scope, Repo: s.RepoName, Outcome: out}
			b, _ := json.MarshalIndent(rep, "", "  ")
			res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}, StructuredContent: json.RawMessage(b)}
			res.IsError = out.Action == "failed"
			return res, nil, nil
		})
}

// DecisionImportReport is codeboard_import_decisions's result.
type DecisionImportReport struct {
	Path   string         `json:"path"`
	Scope  string         `json:"scope"`
	Repo   string         `json:"repo"`
	Report DecisionReport `json:"import"`
}

const importDecisionsDescription = "Import a local repository's decision records (docs/decisions/*.md and docs/adr/**/*.md, " +
	"or the decisions patterns in .codeboard/config) as decision memories now, from the checked-out commit of its " +
	"default branch, after syncing it. Imports are proposals: they start cited or unverified and wait in the portal's " +
	"review queue; nothing here approves. The scope must have imports turned on by a maintainer (with source mode full); " +
	"when they are off, the result says why and changes nothing. Each record is sent: a memory is revised only when " +
	"its imported text changed. Defaults as codeboard_sync."

type importDecisionsIn struct {
	Path  string `json:"path,omitempty" jsonschema:"a directory in a local git repository, absolute or relative to this worktree (default: this worktree)"`
	Repo  string `json:"repo,omitempty" jsonschema:"repository name on the server (default: this session's for this worktree, else the repository directory's name)"`
	Scope string `json:"scope,omitempty" jsonschema:"scope that owns the repository's graph (default: this session's)"`
}

func registerImportDecisionsTool(local *mcp.Server, o ProxyOptions) {
	mcp.AddTool(local, &mcp.Tool{Name: "codeboard_import_decisions", Description: importDecisionsDescription,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: ptr(false)}},
		func(ctx context.Context, _ *mcp.CallToolRequest, in importDecisionsIn) (*mcp.CallToolResult, any, error) {
			s, err := syncerFor(o, SyncRequest{Path: in.Path, Repo: in.Repo, Scope: in.Scope})
			if err != nil {
				return toolError("invalid_argument", err.Error()), nil, nil
			}
			r, err := s.ImportDecisions(ctx)
			if err != nil {
				return toolError("failed", err.Error()), nil, nil
			}
			rep := DecisionImportReport{Path: s.Repo.Root, Scope: s.Scope, Repo: s.RepoName, Report: r}
			b, _ := json.MarshalIndent(rep, "", "  ")
			res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}, StructuredContent: json.RawMessage(b)}
			res.IsError = r.Failed > 0 && r.Created+r.Updated+r.Renamed == 0
			return res, nil, nil
		})
}

// ReportToolResult is codeboard_report's result.
type ReportToolResult struct {
	Path   string    `json:"path"`
	Scope  string    `json:"scope"`
	Repo   string    `json:"repo"`
	Report ReportNow `json:"report"`
}

const reportToolDescription = "Write the code graph report (size, hubs, communities, surprising connections, questions " +
	"to ask) of a local repository's checked-out branch into its working tree as Markdown, after syncing it. Default " +
	"file: the repository's report path in .codeboard/config, else GRAPH_REPORT.md at its root; file picks another " +
	".md path inside the repository. A file that is not a graph report, or a symlink, is never overwritten. While the " +
	"server is still computing hubs and communities it waits up to wait_seconds (default 60), and the report says if " +
	"they are still pending. Defaults as codeboard_sync."

type reportToolIn struct {
	Path        string `json:"path,omitempty" jsonschema:"a directory in a local git repository, absolute or relative to this worktree (default: this worktree)"`
	Repo        string `json:"repo,omitempty" jsonschema:"repository name on the server (default: this session's for this worktree, else the repository directory's name)"`
	Scope       string `json:"scope,omitempty" jsonschema:"scope that owns the repository's graph (default: this session's)"`
	File        string `json:"file,omitempty" jsonschema:"where to write it: a slash-separated .md path relative to the repository root, outside .git (default: .codeboard/config's report path, else GRAPH_REPORT.md)"`
	WaitSeconds *int   `json:"wait_seconds,omitempty" jsonschema:"how long to wait for pending analytics, 0-300 (default 60; 0 writes the report as it is)"`
}

const (
	defaultReportToolWait = 60 * time.Second
	maxReportToolWait     = 5 * time.Minute
)

func registerReportTool(local *mcp.Server, o ProxyOptions) {
	mcp.AddTool(local, &mcp.Tool{Name: "codeboard_report", Description: reportToolDescription,
		Annotations: &mcp.ToolAnnotations{DestructiveHint: ptr(false), IdempotentHint: true, OpenWorldHint: ptr(false)}},
		func(ctx context.Context, _ *mcp.CallToolRequest, in reportToolIn) (*mcp.CallToolResult, any, error) {
			wait := defaultReportToolWait
			if in.WaitSeconds != nil {
				wait = min(max(time.Duration(*in.WaitSeconds)*time.Second, 0), maxReportToolWait)
			}
			s, err := syncerFor(o, SyncRequest{Path: in.Path, Repo: in.Repo, Scope: in.Scope})
			if err != nil {
				return toolError("invalid_argument", err.Error()), nil, nil
			}
			r, err := s.WriteReportNow(ctx, in.File, wait)
			if err != nil {
				return toolError("failed", err.Error()), nil, nil
			}
			rep := ReportToolResult{Path: s.Repo.Root, Scope: s.Scope, Repo: s.RepoName, Report: r}
			b, _ := json.MarshalIndent(rep, "", "  ")
			res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}, StructuredContent: json.RawMessage(b)}
			res.IsError = r.Skipped != ""
			return res, nil, nil
		})
}

// syncerFor is the Syncer a codeboard_sync call runs: this session's own
// (so the sync shares its watcher's state) when the call addresses this
// worktree as the session does, else a one-off one.
func syncerFor(o ProxyOptions, in SyncRequest) (*Syncer, error) {
	dir := in.Path
	if dir == "" {
		dir = o.RepoRoot
	} else if !filepath.IsAbs(dir) && o.RepoRoot != "" {
		// The daemon's working directory is not the session's.
		dir = filepath.Join(o.RepoRoot, dir)
	}
	if dir == "" {
		return nil, errors.New("path is required: this session has no worktree")
	}
	if s := o.Syncer; s != nil && (in.Scope == "" || in.Scope == s.Scope) && (in.Repo == "" || in.Repo == s.RepoName) {
		if r, err := OpenRepo(dir); err == nil && r.GitDir == s.Repo.GitDir {
			return s, nil
		}
	}
	return o.OpenSyncer(dir, in.Scope, in.Repo)
}
