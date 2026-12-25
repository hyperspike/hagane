package graphsvc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/server"
)

// The planning file (docs/design/planning.md §6): issues, projects and
// iterations, and what links them to each other and to code. Only
// WritePlanning writes it, never a build: Hagane's graph worker rewrites
// it after every build of the default branch, and whenever issues and
// projects change.

// Limits on resolved_by: the merges read per issue (the newest), the
// lines of a file's diff placed in declarations, and the code an issue
// reaches. Limits on reading the merges' diffs: those read from gitdb per
// call, how many at once, the lines kept of one, and the lines one call
// holds (about 16 MB).
const (
	maxIssueMerges = 3
	maxDiffLines   = 2000
	maxResolvedBy  = 100
	maxColdDiffs   = 1000
	maxDiffReaders = 8
	maxChangeLines = 5000
	maxPassLines   = 2_000_000
)

// resolvedConfidence falls as a change spreads: a change of one file is
// about that file; one of a hundred is about each of them much less.
func resolvedConfidence(files int) int {
	switch {
	case files <= 1:
		return 90
	case files <= 3:
		return 80
	case files <= 8:
		return 70
	case files <= 20:
		return 50
	case files <= 50:
		return 30
	}
	return 20
}

// change is what a merge commit changed against its first parent: the
// paths, and per path the new side's lines it added or removed next to.
type change struct {
	paths []string
	lines map[string][]int
}

// mergeChange reads what commit changed, through the commit's diff with
// its first parent: a merge commit's is the whole pull request, as a
// squash's is. A rebased or fast-forwarded pull request's is its last
// commit's. At most maxChangeLines lines are kept of it.
func (s *Service) mergeChange(ctx context.Context, repo server.RepoKey, commit string) (*change, error) {
	v, _, err := s.git.CommitView(server.AsService(ctx), repo, commit)
	if err != nil {
		return nil, err
	}
	ch := &change{lines: map[string][]int{}}
	budget := maxChangeLines
	for _, f := range v.Files {
		if string(f.Status) == "deleted" {
			continue
		}
		ch.paths = append(ch.paths, f.Path)
		ls := patchLines(f.Patch, min(maxDiffLines, budget))
		budget -= len(ls)
		ch.lines[f.Path] = ls
	}
	return ch, nil
}

func (c *change) lineCount() int {
	n := len(c.paths)
	for _, ls := range c.lines {
		n += len(ls)
	}
	return n
}

// patchLines are the new side's lines a unified diff adds, and for a
// removal the line it was removed before, at most limit.
func patchLines(patch string, limit int) []int {
	var out []int
	line := 0
	for _, l := range strings.Split(patch, "\n") {
		if len(out) >= limit {
			break
		}
		switch {
		case strings.HasPrefix(l, "@@"):
			// @@ -a,b +c,d @@
			if i := strings.Index(l, "+"); i >= 0 {
				f := strings.FieldsFunc(l[i+1:], func(r rune) bool { return r == ',' || r == ' ' })
				if len(f) > 0 {
					line, _ = strconv.Atoi(f[0])
				}
			}
		case strings.HasPrefix(l, "+"):
			if len(out) == 0 || out[len(out)-1] != line {
				out = append(out, line)
			}
			line++
		case strings.HasPrefix(l, "-"):
			if len(out) == 0 || out[len(out)-1] != line {
				out = append(out, line)
			}
		case strings.HasPrefix(l, `\`):
		default:
			line++
		}
	}
	return out
}

// locator places a file's line in its innermost declaration, as
// codegraph.Service.Locate does.
type locator func(path string, line int) string

// resolved is the code each issue's merges changed: its files and the
// declarations their changed lines are in, with a confidence by how far
// each change spread. A merge's change is read from gitdb once and kept
// (b.Changes); a merge that can't be read is left out. Changes not kept
// yet are read maxDiffReaders at a time, at most maxColdDiffs a call, and
// at most maxPassLines lines are held: unread lists the issues with a
// merge left out so, whose resolved_by the caller keeps as it was, and
// partial says the next call should read on.
func (s *Service) resolved(ctx context.Context, b server.GraphPlanningBuild) (out map[int64][]*change, unread map[int64]bool, partial bool) {
	out, unread = map[int64][]*change{}, map[int64]bool{}
	issues := map[string][]int64{}
	var commits []string
	for _, is := range b.Planning.Issues {
		ms := slices.Clone(is.Merges)
		slices.SortFunc(ms, func(a, b server.PlanningMerge) int { return int(b.Pull - a.Pull) })
		for _, m := range ms[:min(len(ms), maxIssueMerges)] {
			if m.Commit == "" {
				continue
			}
			if _, seen := issues[m.Commit]; !seen {
				commits = append(commits, m.Commit)
			}
			issues[m.Commit] = append(issues[m.Commit], is.Number)
		}
	}
	held := 0
	got := map[string]*change{}
	add := func(c string, ch *change) bool {
		if held+ch.lineCount() > maxPassLines {
			return false
		}
		held += ch.lineCount()
		got[c] = ch
		return true
	}
	// Kept ones first, in batches.
	for start := 0; start < len(commits) && b.Changes != nil; start += 1000 {
		batch := commits[start:min(len(commits), start+1000)]
		kept, err := b.Changes.Get(ctx, batch)
		if err != nil {
			slog.WarnContext(ctx, "graph planning: the merges' changes", "repo", b.Repo.ID, "err", err)
			break
		}
		for _, c := range batch {
			if k, ok := kept[c]; ok {
				add(c, &change{paths: k.Paths, lines: k.Lines})
			}
		}
	}
	var cold []string
	for _, c := range commits {
		if _, ok := got[c]; !ok {
			cold = append(cold, c)
		}
	}
	if len(cold) > maxColdDiffs {
		cold, partial = cold[:maxColdDiffs], true
	}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, maxDiffReaders)
	for _, c := range cold {
		if ctx.Err() != nil {
			partial = true
			break
		}
		sem <- struct{}{}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			ch, err := s.mergeChange(ctx, b.Repo.RepoKey, c)
			if err != nil {
				slog.WarnContext(ctx, "graph planning: a merge's change", "repo", b.Repo.ID, "commit", c, "err", err)
				return
			}
			if b.Changes != nil {
				if err := b.Changes.Put(ctx, c, server.MergeChange{Paths: ch.paths, Lines: ch.lines}); err != nil {
					slog.WarnContext(ctx, "graph planning: keep a merge's change", "repo", b.Repo.ID, "commit", c, "err", err)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			add(c, ch)
		}()
	}
	wg.Wait()
	for _, c := range commits {
		ch, ok := got[c]
		for _, n := range issues[c] {
			if ok {
				out[n] = append(out[n], ch)
			} else {
				unread[n] = true
			}
		}
	}
	return out, unread, partial
}

// changedPaths are every path the changes name.
func changedPaths(rs map[int64][]*change) []string {
	seen := map[string]bool{}
	var out []string
	for _, chs := range rs {
		for _, ch := range chs {
			for _, p := range ch.paths {
				if !seen[p] {
					seen[p] = true
					out = append(out, p)
				}
			}
		}
	}
	slices.Sort(out)
	return out
}

// planningFile is pl as the graph's planning file: an issue node for each
// issue, a project node for each project, an iteration node for each
// iteration an issue is in, and the edges. rs are the issues' changes, and
// locate and have place them in the graph's code.
func planningFile(pl *server.GraphPlanning, rs map[int64][]*change, locate locator, have func(string) bool) codegraph.File {
	f := codegraph.File{Path: codegraph.PlanningPath}
	edge := func(src, dst, kind, prov string, conf int) {
		f.Edges = append(f.Edges, codegraph.Edge{Src: src, Dst: dst, Kind: kind, Provenance: prov, Confidence: conf})
	}
	inGraph := map[int64]bool{}
	for _, is := range pl.Issues {
		inGraph[is.Number] = true
	}
	projects := map[string]server.PlanningProject{}
	for _, p := range pl.Projects {
		projects[p.ID] = p
		f.Nodes = append(f.Nodes, codegraph.Node{Key: codegraph.ProjectKey(p.Owner, p.Number), Kind: codegraph.ProjectKind,
			Name: p.Title, QualifiedName: fmt.Sprintf("%s/%d", p.Owner, p.Number),
			Attrs: map[string]any{"project_id": p.ID, "owner": p.Owner, "number": p.Number, "public": p.Public, "closed": p.Closed, "linked": p.Linked}})
	}
	iterations := map[string]bool{}
	for _, is := range pl.Issues {
		key := codegraph.IssueKey(is.Number)
		attrs := map[string]any{"number": is.Number, "state": is.State}
		set := func(k string, v any, ok bool) {
			if ok {
				attrs[k] = v
			}
		}
		set("state_reason", is.StateReason, is.StateReason != "")
		set("type", is.Type, is.Type != "")
		set("labels", is.Labels, len(is.Labels) > 0)
		set("fields", is.Fields, len(is.Fields) > 0)
		// Links within the graph are edges; others are named.
		refs := func(rs []server.PlanningRef) []server.PlanningRef {
			var out []server.PlanningRef
			for _, r := range rs {
				if r.Ref != "" {
					out = append(out, r)
				}
			}
			return out
		}
		blocked := false
		for _, b := range is.BlockedBy {
			blocked = blocked || b.State == "open"
		}
		set("blocked", true, blocked)
		set("blocked_by", refs(is.BlockedBy), len(refs(is.BlockedBy)) > 0)
		set("blocking", refs(is.Blocking), len(refs(is.Blocking)) > 0)
		set("related", refs(is.Related), len(refs(is.Related)) > 0)
		if is.Parent != nil {
			if is.Parent.Ref != "" {
				attrs["parent"] = is.Parent
			} else if inGraph[is.Parent.Number] {
				edge(key, codegraph.IssueKey(is.Parent.Number), codegraph.ChildOfKind, codegraph.ProvenanceExtracted, 100)
			}
		}
		for _, b := range is.Blocking {
			if b.Ref == "" && inGraph[b.Number] {
				edge(key, codegraph.IssueKey(b.Number), codegraph.BlocksKind, codegraph.ProvenanceExtracted, 100)
			}
		}
		for _, r := range is.Related {
			// Once, from the smaller number.
			if r.Ref == "" && inGraph[r.Number] && is.Number < r.Number {
				edge(key, codegraph.IssueKey(r.Number), codegraph.RelatesToKind, codegraph.ProvenanceExtracted, 100)
			}
		}
		var items []map[string]any
		for _, it := range is.Projects {
			p, ok := projects[it.ProjectID]
			if !ok {
				continue
			}
			pkey := codegraph.ProjectKey(p.Owner, p.Number)
			edge(key, pkey, codegraph.InProjectKind, codegraph.ProvenanceExtracted, 100)
			item := map[string]any{"project_id": p.ID, "project": fmt.Sprintf("%s/%d", p.Owner, p.Number), "title": p.Title}
			if it.Status != "" {
				item["status"] = it.Status
			}
			var its []map[string]any
			for _, x := range it.Iterations {
				ikey := codegraph.IterationKey(p.Owner, p.Number, x.ID)
				if !iterations[ikey] {
					iterations[ikey] = true
					f.Nodes = append(f.Nodes, codegraph.Node{Key: ikey, Kind: codegraph.IterationKind, Name: x.Title,
						QualifiedName: fmt.Sprintf("%s/%d %s", p.Owner, p.Number, x.Title),
						Attrs: map[string]any{"project_id": p.ID, "project": fmt.Sprintf("%s/%d", p.Owner, p.Number),
							"field": x.Field, "start_date": x.StartDate, "duration": x.Duration}})
				}
				edge(key, ikey, codegraph.InIterationKind, codegraph.ProvenanceExtracted, 100)
				its = append(its, map[string]any{"field": x.Field, "title": x.Title, "start_date": x.StartDate, "duration": x.Duration})
			}
			if len(its) > 0 {
				item["iterations"] = its
			}
			items = append(items, item)
		}
		set("projects", items, len(items) > 0)
		// The code its merges changed, each target at its best confidence.
		best := map[string]int{}
		var order []string
		for _, ch := range rs[is.Number] {
			conf := resolvedConfidence(len(ch.paths))
			for _, p := range ch.paths {
				if !have(p) {
					continue
				}
				targets := []string{p}
				for _, l := range ch.lines[p] {
					if k := locate(p, l); k != "" {
						targets = append(targets, k)
					}
				}
				for _, t := range targets {
					if c, seen := best[t]; !seen {
						best[t] = conf
						order = append(order, t)
					} else if conf > c {
						best[t] = conf
					}
				}
			}
		}
		slices.SortStableFunc(order, func(a, b string) int { return best[b] - best[a] })
		for _, t := range order[:min(len(order), maxResolvedBy)] {
			edge(key, t, codegraph.ResolvedByKind, codegraph.ProvenanceInferred, best[t])
		}
		summary := is.State
		if is.Type != "" {
			summary += " · " + is.Type
		}
		if len(is.Labels) > 0 {
			summary += " · " + strings.Join(is.Labels, ", ")
		}
		f.Nodes = append(f.Nodes, codegraph.Node{Key: key, Kind: codegraph.IssueKind, Name: is.Title,
			QualifiedName: fmt.Sprintf("%s/%s#%d", pl.Owner, pl.Repo, is.Number), Summary: summary, Attrs: attrs})
	}
	slices.SortFunc(f.Nodes, func(a, b codegraph.Node) int { return strings.Compare(a.Key, b.Key) })
	return f
}

// WritePlanning brings the planning files of the repo's graphs to
// b.Planning: the default branch's (b.Branch) gets it, and every other
// branch's loses any it has. A nil b.Planning removes them all. The code
// the issues' merges changed is placed in the default branch graph's
// declarations as they are now.
func (s *Service) WritePlanning(ctx context.Context, b server.GraphPlanningBuild) (server.GraphPlanningWritten, error) {
	var out server.GraphPlanningWritten
	c, repo, err := builder(b.Repo, false)
	if err != nil {
		return out, err
	}
	org, err := uuid.Parse(b.Repo.OrgID)
	if err != nil {
		return out, fmt.Errorf("graph: org id %q: %w", b.Repo.OrgID, err)
	}
	ref := codegraph.GraphRef{RepoID: repo, Ref: b.Branch}
	var f *codegraph.File
	if b.Planning != nil {
		rs, unread, partial := s.resolved(ctx, b)
		_, loc, err := s.graph.Locate(ctx, c, ref, changedPaths(rs))
		switch {
		case errors.Is(err, codegraph.ErrNoGraph) || errors.Is(err, access.ErrNotFound):
			// No graph of the default branch yet: its first build queues
			// a rewrite.
		case err != nil:
			return out, fmt.Errorf("graph planning: locate: %w", err)
		default:
			// A path the graph lacks makes an edge that is dropped.
			pf := planningFile(b.Planning, rs, locator(loc), func(string) bool { return true })
			// An issue with a merge not read this time keeps the code it
			// had, so a partial rewrite takes nothing away.
			if len(unread) > 0 {
				prev, err := s.graph.PlanningResolvedBy(ctx, c, ref)
				if err != nil {
					return out, fmt.Errorf("graph planning: %w", err)
				}
				keepResolved(&pf, prev, unread)
			}
			f, out.Partial = &pf, partial
		}
	}
	w, err := s.graph.WritePlanning(ctx, c, repo, org, b.Name, b.Branch, f)
	if errors.Is(err, codegraph.ErrPlanningBusy) {
		return out, fmt.Errorf("%w: %w", server.ErrGraphBusy, err)
	}
	if err != nil {
		return out, fmt.Errorf("graph planning: %w", err)
	}
	out.Written, out.Changed = w.Written, w.Changed
	return out, nil
}

// keepResolved adds to f the resolved_by edges prev has of the unread
// issues and f lacks, at most maxResolvedBy an issue.
func keepResolved(f *codegraph.File, prev map[string][]codegraph.Edge, unread map[int64]bool) {
	have := map[string]int{}
	for _, e := range f.Edges {
		if e.Kind == codegraph.ResolvedByKind {
			have[e.Src]++
			have[e.Src+"\x00"+e.Dst] = 1
		}
	}
	for n := range unread {
		key := codegraph.IssueKey(n)
		for _, e := range prev[key] {
			if have[key] >= maxResolvedBy {
				break
			}
			if have[key+"\x00"+e.Dst] == 0 {
				have[key+"\x00"+e.Dst] = 1
				have[key]++
				f.Edges = append(f.Edges, e)
			}
		}
	}
}

// IssuesTouching is issues_touching(node).
func (s *Service) IssuesTouching(ctx context.Context, r server.GraphRepo, key string, p api.ListGraphIssuesTouchingParams) (api.GraphIssuesTouching, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphIssuesTouching{}, err
	}
	g, root, ts, err := s.graph.IssuesTouching(ctx, c.Caller, c.ref, key, string(p.State), p.Limit)
	if err != nil {
		return api.GraphIssuesTouching{}, mapErr(err)
	}
	return api.GraphIssuesTouching{Ref: g.Ref, CommitId: g.HeadCommit, Node: node(root), Issues: issueTouches(ts)}, nil
}

// IssueCode is code_of(issue).
func (s *Service) IssueCode(ctx context.Context, r server.GraphRepo, number int64, p api.GetGraphIssueCodeParams) (api.GraphIssueCode, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphIssueCode{}, err
	}
	g, t, err := s.graph.IssueCode(ctx, c.Caller, c.ref, number, p.Limit)
	if err != nil {
		return api.GraphIssueCode{}, mapErr(err)
	}
	it := issueTouch(t)
	return api.GraphIssueCode{Ref: g.Ref, CommitId: g.HeadCommit, Issue: it.Issue, Code: it.Code}, nil
}

// BlockedNear is blocked_near(paths).
func (s *Service) BlockedNear(ctx context.Context, r server.GraphRepo, p api.ListGraphBlockedNearParams) (api.GraphBlockedNear, error) {
	c, err := read(r, p.Ref, "")
	if err != nil {
		return api.GraphBlockedNear{}, err
	}
	g, ts, err := s.graph.BlockedNear(ctx, c.Caller, c.ref, p.Path, p.Limit)
	if err != nil {
		return api.GraphBlockedNear{}, mapErr(err)
	}
	return api.GraphBlockedNear{Ref: g.Ref, CommitId: g.HeadCommit, Issues: issueTouches(ts)}, nil
}

func issueTouches(ts []codegraph.IssueTouch) []api.GraphIssueTouch {
	out := make([]api.GraphIssueTouch, 0, len(ts))
	for _, t := range ts {
		out = append(out, issueTouch(t))
	}
	return out
}

func issueTouch(t codegraph.IssueTouch) api.GraphIssueTouch {
	out := api.GraphIssueTouch{Issue: issue(t.Issue), Via: t.Via, Code: make([]api.GraphCodeTouch, 0, len(t.Code)),
		Blockers: issueRefs(t.Blocker), Blocks: issueRefs(t.Blocks)}
	for _, c := range t.Code {
		out.Code = append(out.Code, api.GraphCodeTouch{Node: node(c.Node), Confidence: c.Confidence, Via: c.Via})
	}
	return out
}

func issue(i codegraph.PlanningIssue) api.GraphIssue {
	out := api.GraphIssue{Key: i.Key, Number: i.Number, Title: i.Title, State: i.State,
		StateReason: i.StateReason, Type: i.Type, Labels: i.Labels, Fields: i.Fields, Blocked: i.Blocked,
		BlockedBy: issueRefs(i.BlockedBy), Blocking: issueRefs(i.Blocking), Related: issueRefs(i.Related)}
	if i.Parent != nil {
		out.Parent = api.GraphIssueRef(*i.Parent)
	}
	for _, p := range i.Projects {
		ap := api.GraphIssueProject{ProjectId: p.ProjectID, Project: p.Project, Title: p.Title, Status: p.Status}
		for _, it := range p.Iterations {
			ap.Iterations = append(ap.Iterations, api.GraphIssueIteration{Field: it.Field, Title: it.Title, StartDate: it.StartDate, Duration: it.Duration})
		}
		out.Projects = append(out.Projects, ap)
	}
	return out
}

func issueRefs(rs []codegraph.IssueRef) []api.GraphIssueRef {
	var out []api.GraphIssueRef
	for _, r := range rs {
		out = append(out, api.GraphIssueRef(r))
	}
	return out
}
