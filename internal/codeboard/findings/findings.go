// Package findings stores lint and SAST findings imported from SARIF for a
// repository branch, mapped to the code graph's declarations. See
// docs/decisions/code-graph-findings.md.
//
// The client reads the SARIF that CI already produces (ParseSARIF) and
// sends its results; the server treats every field as untrusted: it caps
// and redacts messages, keeps only paths inside the repository, derives a
// stable fingerprint, and maps each finding to the innermost declaration
// at its line. An upload replaces the branch's findings from that tool.
// Findings are a map of the repository's weaknesses, so only writers of
// the scope read them.
package findings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/postgres"
	"github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
)

// Limits on an upload.
const (
	MaxFindings  = 50000
	MaxRuns      = 50
	maxMessage   = 1000
	maxRuleID    = 200
	maxTool      = 100
	maxPath      = 1024
	DefaultLimit = 50
	MaxLimit     = 500
)

// Service stores and lists findings.
type Service struct {
	pool   *pgxpool.Pool
	graphs *codegraph.Service
	// AfterUpload, when set, runs after an upload commits (todos re-check
	// the findings they cite). It must not fail the upload.
	AfterUpload func(ctx context.Context, p access.Caller, scope, repo, ref string)
}

// New returns the service.
func New(pool *pgxpool.Pool, graphs *codegraph.Service) *Service {
	return &Service{pool: pool, graphs: graphs}
}

// UploadInput is one upload: the runs of a SARIF log for a branch at a
// commit.
type UploadInput struct {
	Scope, Repo, Ref, Commit string
	Runs                     []Run
}

// ToolResult says what an upload did for one tool.
type ToolResult struct {
	Tool string `json:"tool"`
	// Stored counts findings stored, Suppressed those of them the tool
	// marked suppressed; Replaced the previous upload's findings removed;
	// Skipped results that were invalid or repeated a fingerprint.
	Stored     int64 `json:"stored"`
	Suppressed int   `json:"suppressed"`
	Replaced   int64 `json:"replaced"`
	Skipped    int   `json:"skipped"`
	// Introduced and Fixed compare with the tool's previous upload on the
	// branch; Baseline marks its first, which introduces nothing.
	Introduced int  `json:"introduced"`
	Fixed      int  `json:"fixed"`
	Baseline   bool `json:"baseline,omitempty"`
	// StyleSkipped counts style findings left out: the scope does not
	// store them (Service.SetStyle).
	StyleSkipped int `json:"style_skipped,omitempty"`
}

// UploadResult is an upload's outcome.
type UploadResult struct {
	Graph codegraph.Graph `json:"graph"`
	Tools []ToolResult    `json:"tools"`
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

// Upload replaces, per tool, the branch's findings with the upload's. The
// branch's graph must exist: it names the repository and maps findings to
// declarations. Needs writer on the scope.
func (s *Service) Upload(ctx context.Context, p access.Caller, in UploadInput) (UploadResult, error) {
	var out UploadResult
	in.Commit = strings.ToLower(strings.TrimSpace(in.Commit))
	if !commitRE.MatchString(in.Commit) {
		return out, &access.ValidationError{Msg: "commit must be a hexadecimal commit hash"}
	}
	if len(in.Runs) == 0 || len(in.Runs) > MaxRuns {
		return out, &access.ValidationError{Msg: fmt.Sprintf("an upload has 1 to %d runs", MaxRuns)}
	}
	// One run per tool: SARIF may split a tool across runs.
	byTool := map[string]*Run{}
	var tools []string
	total, paths := 0, map[string]bool{}
	for _, r := range in.Runs {
		tool := strings.TrimSpace(r.Tool)
		if tool == "" || len(tool) > maxTool || strings.ContainsFunc(tool, func(c rune) bool { return c == '|' || unicode.IsControl(c) }) {
			return out, &access.ValidationError{Msg: fmt.Sprintf("tool name %q: 1 to %d characters, no '|' or control characters", tool, maxTool)}
		}
		run, ok := byTool[tool]
		if !ok {
			run = &Run{Tool: tool, Version: r.Version}
			byTool[tool] = run
			tools = append(tools, tool)
		}
		run.Findings = append(run.Findings, r.Findings...)
		run.Skipped += r.Skipped
		total += len(r.Findings)
		for _, f := range r.Findings {
			if p, ok := cleanPath(f.Path); ok {
				paths[p] = true
			}
		}
	}
	if total > MaxFindings {
		return out, &access.ValidationError{Msg: fmt.Sprintf("an upload has at most %d findings; this has %d", MaxFindings, total)}
	}
	g, locate, err := s.graphs.Locate(ctx, p, codegraph.GraphRef{Scope: in.Scope, Repo: in.Repo, Ref: in.Ref}, keys(paths))
	if err != nil {
		return out, err
	}
	out.Graph = g
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, in.Scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleWriter); err != nil {
			return err
		}
		styleOn, err := tx.Q.FindingStyleEnabled(ctx, sc.ID)
		if err != nil {
			return err
		}
		out.Tools = out.Tools[:0]
		for _, tool := range tools {
			run := byTool[tool]
			res := ToolResult{Tool: tool, Skipped: run.Skipped}
			params := db.InsertFindingsParams{OrgID: sc.OrgID, ScopeID: sc.ID, Repo: g.Repo, Ref: g.Ref, FoundCommit: in.Commit,
				Tool: tool, ToolVersion: truncate(run.Version, maxTool), UploadedBy: p.ID}
			prev, err := tx.Q.ToolFindings(ctx, db.ToolFindingsParams{ScopeID: sc.ID, Repo: g.Repo, Ref: g.Ref, Tool: tool})
			if err != nil {
				return err
			}
			uploaded, err := tx.Q.ToolUploaded(ctx, db.ToolUploadedParams{ScopeID: sc.ID, Repo: g.Repo, Ref: g.Ref, Tool: tool})
			if err != nil {
				return err
			}
			res.Baseline = !uploaded && len(prev) == 0
			before := make(map[string]db.CodeFinding, len(prev))
			for _, r := range prev {
				before[r.Fingerprint] = r
			}
			var changes []change
			seen := map[string]bool{}
			for _, f := range run.Findings {
				if f.Category == Style && !styleOn {
					res.StyleSkipped++
					continue
				}
				row, ok := clean(tool, f, locate)
				if !ok || seen[row.fingerprint] {
					res.Skipped++
					continue
				}
				seen[row.fingerprint] = true
				params.RuleIds = append(params.RuleIds, row.RuleID)
				params.Severities = append(params.Severities, row.Level)
				params.Categories = append(params.Categories, row.Category)
				params.Paths = append(params.Paths, row.Path)
				params.StartLines = append(params.StartLines, int32(row.StartLine))
				params.EndLines = append(params.EndLines, int32(row.EndLine))
				params.NodeKeys = append(params.NodeKeys, row.node)
				params.Messages = append(params.Messages, row.Message)
				params.Fingerprints = append(params.Fingerprints, row.fingerprint)
				params.Suppressed = append(params.Suppressed, row.Suppressed)
				first := in.Commit
				if old, ok := before[row.fingerprint]; ok {
					first = old.FoundCommit
					if old.FirstSeenCommit != nil {
						first = *old.FirstSeenCommit
					}
				} else if !res.Baseline {
					changes = append(changes, change{kind: Introduced, row: changeRow{row.fingerprint, row.RuleID, row.Level,
						row.Category, row.Path, row.StartLine, row.node, row.Message, row.Suppressed}})
				}
				params.FirstSeenCommits = append(params.FirstSeenCommits, first)
				if row.Suppressed {
					res.Suppressed++
				}
			}
			for _, r := range prev {
				if !seen[r.Fingerprint] {
					node := ""
					if r.NodeKey != nil {
						node = *r.NodeKey
					}
					changes = append(changes, change{kind: Fixed, row: changeRow{r.Fingerprint, r.RuleID, r.Severity, r.Category,
						r.Path, int(r.StartLine), node, r.Message, r.Suppressed}})
				}
			}
			if res.Replaced, err = tx.Q.DeleteToolFindings(ctx, db.DeleteToolFindingsParams{ScopeID: sc.ID, Repo: g.Repo,
				Ref: g.Ref, Tool: tool}); err != nil {
				return err
			}
			if len(params.RuleIds) > 0 {
				if res.Stored, err = tx.Q.InsertFindings(ctx, params); err != nil {
					return access.MapDBError(err)
				}
			}
			if err := logUpload(ctx, tx.Q, sc, g, tool, in.Commit, p, &res, changes); err != nil {
				return err
			}
			out.Tools = append(out.Tools, res)
		}
		return memory.AuditTx(ctx, tx, sc.OrgID, p.ID, "code_findings.upload", "scope", sc.ID.String(), &sc.ID,
			map[string]any{"repo": g.Repo, "ref": g.Ref, "tools": len(tools), "findings": total})
	})
	if err == nil && s.AfterUpload != nil {
		s.AfterUpload(context.WithoutCancel(ctx), p, in.Scope, g.Repo, g.Ref)
	}
	return out, err
}

type cleaned struct {
	Finding
	node, fingerprint string
}

// clean validates one finding and derives what the server stores.
func clean(tool string, f Finding, locate func(string, int) string) (cleaned, bool) {
	var c cleaned
	p, ok := cleanPath(f.Path)
	rule := strings.TrimSpace(f.RuleID)
	if !ok || rule == "" || len(rule) > maxRuleID || strings.ContainsFunc(rule, unicode.IsControl) {
		return c, false
	}
	switch f.Level {
	case LevelError, LevelWarn, LevelNote:
	default:
		return c, false
	}
	if f.Category != Security && f.Category != Correctness && f.Category != Style {
		return c, false
	}
	c.Finding = f
	c.RuleID, c.Path = rule, p
	c.StartLine, c.EndLine = max(f.StartLine, 0), max(f.EndLine, f.StartLine, 0)
	red, _ := secrets.Redact(f.Message)
	c.Message = truncate(oneLine(red), maxMessage)
	if c.StartLine > 0 {
		c.node = locate(p, c.StartLine)
	}
	// The tool's fingerprint, when it gives one, else the rule, where it
	// is (declaration, else file) and the message with numbers taken out,
	// so the key survives unrelated edits that move lines.
	basis := []string{tool, rule, f.Fingerprint}
	if f.Fingerprint == "" {
		basis = []string{tool, rule, cmpOr(c.node, p), digits.ReplaceAllString(c.Message, "0")}
	}
	sum := sha256.Sum256([]byte(strings.Join(basis, "\x00")))
	c.fingerprint = hex.EncodeToString(sum[:16])
	return c, true
}

var digits = regexp.MustCompile(`[0-9]+`)

func cleanPath(p string) (string, bool) {
	p = path.Clean(strings.TrimPrefix(strings.TrimSpace(p), "./"))
	if p == "." || p == "" || len(p) > maxPath || strings.HasPrefix(p, "/") || p == ".." || strings.HasPrefix(p, "../") ||
		strings.ContainsFunc(p, unicode.IsControl) {
		return "", false
	}
	return p, true
}

// ListInput selects findings of a branch.
type ListInput struct {
	Scope, Repo, Ref string
	// Path is a file, or a directory (every file under it).
	Path, Node, Rule, Tool, Severity, Category string
	IncludeSuppressed                          bool
	Limit                                      int
	// Baseline, when set, is a branch of the same repository ("" for its
	// main or master graph) whose findings already exist: each listed
	// finding says whether the baseline has it, and New counts those it
	// does not (docs/roadmap/archify-gaps.md, section 4).
	Baseline *string
}

// Listed is a branch's findings.
type Listed struct {
	Graph    codegraph.Graph `json:"graph"`
	Findings []Stored        `json:"findings"`
	// Counts are unsuppressed findings per tool and rule, most first.
	Counts []Count `json:"counts"`
	// With a baseline: the baseline's graph, how many of the branch's
	// unsuppressed findings it lacks (from the tools that uploaded to
	// both), and the tools that uploaded to only one, whose findings are
	// not compared.
	Baseline    *codegraph.Graph `json:"baseline,omitempty"`
	New         *int             `json:"new,omitempty"`
	NotCompared []NotCompared    `json:"not_compared,omitempty"`
}

// Stored is a finding as stored.
type Stored struct {
	Key         string `json:"key"`
	Tool        string `json:"tool"`
	ToolVersion string `json:"tool_version,omitempty"`
	RuleID      string `json:"rule_id"`
	Severity    string `json:"severity"`
	Category    string `json:"category"`
	Path        string `json:"path"`
	StartLine   int    `json:"start_line,omitempty"`
	EndLine     int    `json:"end_line,omitempty"`
	Node        string `json:"node,omitempty"`
	Message     string `json:"message,omitempty"`
	Suppressed  bool   `json:"suppressed,omitempty"`
	FoundCommit string `json:"found_commit"`
	// FirstSeenCommit is the commit of the first upload that had the
	// finding, while it stayed in every upload since (for findings
	// uploaded before history was kept, the first upload after).
	FirstSeenCommit string `json:"first_seen_commit,omitempty"`
	// InBaseline, when listed with a baseline, marks a finding the
	// baseline branch also has.
	InBaseline bool `json:"in_baseline,omitempty"`
}

// Count is how many findings a rule has.
type Count struct {
	Tool     string `json:"tool"`
	RuleID   string `json:"rule_id"`
	Category string `json:"category"`
	N        int    `json:"n"`
}

// List returns a branch's findings, errors first. Needs writer on the
// scope.
func (s *Service) List(ctx context.Context, p access.Caller, in ListInput) (Listed, error) {
	out := Listed{Findings: []Stored{}, Counts: []Count{}}
	switch in.Severity {
	case "", LevelError, LevelWarn, LevelNote:
	default:
		return out, &access.ValidationError{Msg: "severity must be error, warning or note"}
	}
	switch in.Category {
	case "", Security, Correctness, Style:
	default:
		return out, &access.ValidationError{Msg: "category must be security, correctness or style"}
	}
	limit := in.Limit
	if limit <= 0 {
		limit = DefaultLimit
	}
	limit = min(limit, MaxLimit)
	g, _, err := s.graphs.Locate(ctx, p, codegraph.GraphRef{Scope: in.Scope, Repo: in.Repo, Ref: in.Ref}, nil)
	if err != nil {
		return out, err
	}
	out.Graph = g
	var base codegraph.Graph
	if in.Baseline != nil {
		if base, _, err = s.graphs.Locate(ctx, p, codegraph.GraphRef{Scope: in.Scope, Repo: g.Repo, Ref: strings.TrimSpace(*in.Baseline)}, nil); err != nil {
			return out, err
		}
		out.Baseline = &base
	}
	err = postgres.WithActorTx(ctx, s.pool, p.Actor(), func(tx postgres.Tx) error {
		sc, err := memory.ResolveScopeTx(ctx, tx.Q, in.Scope)
		if err != nil {
			return err
		}
		if err := memory.RequireRoleTx(ctx, tx.Q, p, sc.ID, memory.RoleWriter); err != nil {
			return err
		}
		dir := strings.TrimSuffix(in.Path, "/")
		rows, err := tx.Q.ListFindings(ctx, db.ListFindingsParams{ScopeID: sc.ID, Repo: g.Repo, Ref: g.Ref, Path: dir,
			PathPrefix: likePrefix(dir), NodeKey: in.Node, RuleID: in.Rule, Tool: in.Tool, Severity: in.Severity,
			Category: in.Category, IncludeSuppressed: in.IncludeSuppressed, MaxRows: int32(limit)})
		if err != nil {
			return err
		}
		for _, r := range rows {
			out.Findings = append(out.Findings, stored(r))
		}
		if out.Baseline != nil {
			if err := markBaseline(ctx, tx.Q, sc, Branch{Repo: g.Repo, Ref: g.Ref}, Branch{Repo: base.Repo, Ref: base.Ref}, &out); err != nil {
				return err
			}
		}
		counts, err := tx.Q.FindingCounts(ctx, db.FindingCountsParams{ScopeID: sc.ID, Repo: g.Repo, Ref: g.Ref})
		for _, c := range counts {
			out.Counts = append(out.Counts, Count{Tool: c.Tool, RuleID: c.RuleID, Category: c.Category, N: int(c.N)})
		}
		return err
	})
	return out, err
}

// markBaseline compares the branch's findings with the baseline's by key,
// for the tools that uploaded to both: it marks the listed findings the
// baseline has and counts the unsuppressed ones it lacks.
func markBaseline(ctx context.Context, q *db.Queries, sc db.Scope, head, base Branch, out *Listed) error {
	read := func(b Branch) ([]db.CodeFinding, map[string]bool, error) {
		rows, err := q.BranchFindings(ctx, db.BranchFindingsParams{ScopeID: sc.ID, Repo: b.Repo, Ref: b.Ref, MaxRows: maxDiffRows})
		if err != nil {
			return nil, nil, err
		}
		tools, err := branchTools(ctx, q, sc, b, rows)
		return rows, tools, err
	}
	baseRows, baseTools, err := read(base)
	if err != nil {
		return err
	}
	headRows, headTools, err := read(head)
	if err != nil {
		return err
	}
	inBase := make(map[string]bool, len(baseRows))
	for _, r := range baseRows {
		inBase[codegraph.FindingKey(r.Tool, r.Fingerprint)] = true
	}
	n := 0
	for _, r := range headRows {
		if baseTools[r.Tool] && !r.Suppressed && !inBase[codegraph.FindingKey(r.Tool, r.Fingerprint)] {
			n++
		}
	}
	out.New = &n
	for i := range out.Findings {
		out.Findings[i].InBaseline = inBase[out.Findings[i].Key]
	}
	for _, t := range keys(headTools) {
		if !baseTools[t] {
			out.NotCompared = append(out.NotCompared, NotCompared{Tool: t, Reason: "no upload on " + base.Ref})
		}
	}
	return nil
}

func stored(r db.CodeFinding) Stored {
	st := Stored{Key: codegraph.FindingKey(r.Tool, r.Fingerprint), Tool: r.Tool, ToolVersion: r.ToolVersion, RuleID: r.RuleID,
		Severity: r.Severity, Category: r.Category, Path: r.Path, StartLine: int(r.StartLine), EndLine: int(r.EndLine),
		Message: r.Message, Suppressed: r.Suppressed, FoundCommit: r.FoundCommit}
	if r.NodeKey != nil {
		st.Node = *r.NodeKey
	}
	if r.FirstSeenCommit != nil {
		st.FirstSeenCommit = *r.FirstSeenCommit
	}
	return st
}

// likePrefix matches the files under dir, with LIKE's wildcards escaped.
func likePrefix(dir string) string {
	if dir == "" {
		return ""
	}
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(dir) + "/%"
}

func keys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func oneLine(s string) string {
	return strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// Changes an upload logs.
const (
	Introduced = "introduced"
	Fixed      = "fixed"
)

// keepUploads is how many uploads per tool and branch the history keeps.
const keepUploads = 100

type changeRow struct {
	fingerprint, ruleID, severity, category, path string
	startLine                                     int
	node, message                                 string
	suppressed                                    bool
}

type change struct {
	kind string
	row  changeRow
}

// logUpload records one tool's upload and what it introduced and fixed,
// and drops the branch's oldest uploads of the tool past keepUploads.
func logUpload(ctx context.Context, q *db.Queries, sc db.Scope, g codegraph.Graph, tool, commit string, p access.Caller,
	res *ToolResult, changes []change) error {
	for _, c := range changes {
		if c.kind == Introduced {
			res.Introduced++
		} else {
			res.Fixed++
		}
	}
	id, err := q.InsertFindingUpload(ctx, db.InsertFindingUploadParams{OrgID: sc.OrgID, ScopeID: sc.ID, Repo: g.Repo, Ref: g.Ref,
		Tool: tool, CommitSha: commit, Findings: int32(res.Stored), Introduced: int32(res.Introduced), Fixed: int32(res.Fixed),
		Baseline: res.Baseline, UploadedBy: p.ID})
	if err != nil {
		return access.MapDBError(err)
	}
	if len(changes) > 0 {
		args := db.InsertFindingChangesParams{UploadID: id, OrgID: sc.OrgID, ScopeID: sc.ID}
		for _, c := range changes {
			r := c.row
			args.Changes = append(args.Changes, c.kind)
			args.Fingerprints = append(args.Fingerprints, r.fingerprint)
			args.RuleIds = append(args.RuleIds, r.ruleID)
			args.Severities = append(args.Severities, r.severity)
			args.Categories = append(args.Categories, r.category)
			args.Paths = append(args.Paths, r.path)
			args.StartLines = append(args.StartLines, int32(r.startLine))
			args.NodeKeys = append(args.NodeKeys, r.node)
			args.Messages = append(args.Messages, r.message)
			args.Suppressed = append(args.Suppressed, r.suppressed)
		}
		if _, err := q.InsertFindingChanges(ctx, args); err != nil {
			return access.MapDBError(err)
		}
	}
	_, err = q.PruneFindingUploads(ctx, db.PruneFindingUploadsParams{ScopeID: sc.ID, Repo: g.Repo, Ref: g.Ref, Tool: tool,
		Older: keepUploads - 1})
	return err
}
