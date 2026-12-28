package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/agenthide"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/sbom"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Hiding chosen files from agents (docs/design/agent-hidden-files.md).
// For a request made by an agent (its own token, a task's, an outside
// agent's wag grant, or the job token of an agent's Actions run), the
// repo's hidden paths are left out of what the API returns: listings and
// diffs drop them and say how many, reading one is a 404, and archives of
// a repo with any are refused. Whether the caller counts as an agent is
// the store's (hagane_agent_caller), so a person pays one Go comparison.

// hiddenFor is what is hidden from the request's caller in repo id: nil
// for anyone who isn't an agent, and for a repo without patterns.
func (s *Server) hiddenFor(ctx context.Context, id string) (*agenthide.Matcher, error) {
	p := principalFrom(ctx)
	if p == nil || p.Kind == "user" {
		return nil, nil // people are never agents; a bot may be an outside one, or a job's
	}
	rid, err := uuid.Parse(id)
	if err != nil {
		return nil, internalError(err)
	}
	row, err := q(ctx).AgentHiddenPaths(ctx, rid)
	if err != nil {
		return nil, internalError(err)
	}
	return agenthide.New(row.OrgPatterns, row.RepoPatterns), nil
}

// hidden is hiddenFor the request's repo.
func (s *Server) hidden(ctx context.Context) (*agenthide.Matcher, error) {
	r := s.repoFrom(ctx)
	if r == nil {
		return nil, nil
	}
	return s.hiddenFor(ctx, r.ID)
}

// hiddenParts adds m's key to an ETag's parts, so that a filtered answer
// is never another's.
func hiddenParts(m *agenthide.Matcher, parts []string) []string {
	if m == nil {
		return parts
	}
	return append(parts, m.Key())
}

// hiddenNotFound is what reading a hidden path answers: the same as a
// path that isn't there.
func hiddenNotFound() error { return problem(http.StatusNotFound, "not_found", "Not found.") }

// hiddenArchive refuses an agent an archive of a repo that hides files.
func hiddenArchive() error {
	return problem(http.StatusForbidden, "hidden_from_agents",
		"This repository hides files from agents, so an agent can't download it whole. Read it through the API or MCP.")
}

// hiddenWrite refuses an agent a change to a hidden path.
func hiddenWrite() error {
	return problem(http.StatusForbidden, "hidden_from_agents", "This path is hidden from agents, so an agent can't change it.")
}

// hiddenRange refuses a write Hagane would make for an agent that brings
// onto a branch a change to a path repo hides from it: what head changes
// since its merge base with base. gitdb's policy hook can't see these
// writes as the agent's, since Hagane acts for the agent's person, so
// Hagane checks them itself, before writing.
func (s *Server) hiddenRange(ctx context.Context, repo *repoRow, base, head string) error {
	m, err := s.hiddenFor(ctx, repo.ID)
	if m == nil || err != nil {
		return err
	}
	hit, err := s.rangeHidden(ctx, m, repo.key(), base, head)
	if err != nil {
		return gitError(err)
	}
	if hit {
		return problem(http.StatusForbidden, "hidden_from_agents",
			"This would change a file hidden from agents, so an agent can't do it: ask a person.")
	}
	return nil
}

// rangeHidden says whether what head changes since its merge base with
// base touches a path m hides.
func (s *Server) rangeHidden(ctx context.Context, m *agenthide.Matcher, key RepoKey, base, head string) (bool, error) {
	if m == nil {
		return false, nil
	}
	view, _, err := s.git.CompareView(ctx, key, base, head, true, false)
	if err != nil {
		return false, err
	}
	for _, f := range view.Files {
		if m.Any(f.Path, f.OldPath) {
			return true, nil
		}
	}
	return false, nil
}

// dropHidden removes from list the items whose paths m hides, and says
// how many it removed.
func dropHidden[T any](m *agenthide.Matcher, list []T, paths func(T) []string) ([]T, int) {
	if m == nil {
		return list, 0
	}
	n := len(list)
	list = slices.DeleteFunc(list, func(t T) bool { return m.Any(paths(t)...) })
	return list, n - len(list)
}

func diffPaths(f api.FileDiff) []string { return []string{f.Path, f.OldPath} }

// hideCompare leaves m's hidden files out of a comparison of base and
// head: its files, the additions and deletions they bring, and the paths
// that conflict. Mergeable stays as it is: the merge still conflicts.
func (s *Server) hideCompare(ctx context.Context, m *agenthide.Matcher, key RepoKey, base, head string, view *api.CompareView) error {
	if m == nil {
		return nil
	}
	for _, f := range view.Files {
		if m.Any(f.Path, f.OldPath) {
			view.Additions -= int64(f.Additions)
			view.Deletions -= int64(f.Deletions)
		}
	}
	view.Files, view.HiddenFiles = dropHidden(m, view.Files, func(f api.FileStat) []string { return []string{f.Path, f.OldPath} })
	if view.Mergeable.ConflictedPaths == 0 {
		return nil
	}
	cs, err := s.git.ListConflicts(ctx, key, head, base)
	if err != nil {
		return err
	}
	n := 0
	for _, c := range cs {
		if !m.Hidden(c.Path) {
			n++
		}
	}
	view.Mergeable.ConflictedPaths = n
	return nil
}

// hiddenTreeEntries counts the entries of directory dir at commit that m
// hides, over all its pages, so a page's total_entries can leave them
// out.
func (s *Server) hiddenTreeEntries(ctx context.Context, m *agenthide.Matcher, key RepoKey, commit, dir string) (int, error) {
	n, token := 0, ""
	for {
		t, _, err := s.git.TreeView(ctx, key, commit, dir, token, 100, false)
		if err != nil {
			return 0, err
		}
		for _, e := range t.Entries {
			if hiddenEntry(m, e) {
				n++
			}
		}
		if token = t.NextCursor; token == "" {
			return n, nil
		}
	}
}

func hiddenEntry(m *agenthide.Matcher, e api.TreeEntry) bool {
	if e.Type == api.Tree {
		return m.HiddenDir(e.Path)
	}
	return m.Hidden(e.Path)
}

// dropHiddenJSON removes, anywhere in v (a JSON-shaped response), every
// object whose file or path field is hidden, and then every object that
// names, by key, src, dst or node, a node of a hidden file it removed: a
// graph's edges to them, say. It returns how many objects it removed.
func dropHiddenJSON(m *agenthide.Matcher, body any) (int, error) {
	return dropHiddenKeys(m, body, nil)
}

// keyFiles says which file each of a code graph's node keys lives in;
// keys it doesn't know are left out.
type keyFiles func(keys []string) (map[string]string, error)

// keyFields are the fields of a graph answer whose strings are node keys.
var keyFields = []string{"key", "src", "dst", "node", "from", "to", "meet"}

// dropHiddenKeys is dropHiddenJSON for a code graph's answer, which can
// name a node only by its key: an edge's end, a cycle's members, a
// community's top members, a path's meeting point. With files, the keys
// the answer doesn't place in a file are looked up, and those of hidden
// files are left out too, wherever they are. Community labels, which
// name their top members and directory, are redacted when either is
// hidden, or when the answer doesn't carry the community to check; and a
// Mermaid drawing, which no filter reads, is left out.
func dropHiddenKeys(m *agenthide.Matcher, body any, files keyFiles) (int, error) {
	if m == nil {
		return 0, nil
	}
	b, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		return 0, err
	}
	keys := map[string]bool{}
	hiddenObj := func(o map[string]any) bool {
		for _, f := range []string{"file", "path", "old_path"} {
			if p, ok := o[f].(string); ok && p != "" && m.Hidden(p) {
				if k, ok := o["key"].(string); ok && k != "" {
					keys[k] = true
				}
				return true
			}
		}
		return false
	}
	byKey := func(o map[string]any) bool {
		for _, f := range keyFields {
			if k, ok := o[f].(string); ok && keys[k] && f != "meet" {
				return true
			}
		}
		return false
	}
	if o, ok := v.(map[string]any); ok {
		if hiddenObj(o) {
			return 0, errHiddenRoot
		}
		// A read about one node: its own.
		for _, f := range []string{"node", "root"} {
			if n, ok := o[f].(map[string]any); ok && hiddenObj(n) {
				return 0, errHiddenRoot
			}
		}
	}
	n, changed, byKeys := 0, false, false
	// Under a key that names files ("files", "dependent_files"), a string
	// is a path.
	pathList := func(key string) bool { return strings.Contains(key, "file") || strings.Contains(key, "path") }
	var walk func(key string, v any, drop func(map[string]any) bool) any
	walk = func(key string, v any, drop func(map[string]any) bool) any {
		switch t := v.(type) {
		case map[string]any:
			for k, e := range t {
				if o, ok := e.(map[string]any); ok && drop(o) {
					delete(t, k)
					n++
					continue
				}
				if s, ok := e.(string); ok && (k == "meet" && keys[s] || files != nil && k == "mermaid" && s != "") {
					t[k] = ""
					changed = true
					continue
				}
				t[k] = walk(k, e, drop)
			}
			return t
		case []any:
			out := t[:0]
			for _, e := range t {
				if o, ok := e.(map[string]any); ok && drop(o) {
					n++
					continue
				}
				if p, ok := e.(string); ok && (pathList(key) && m.Hidden(p) || byKeys && keys[p]) {
					n++
					continue
				}
				out = append(out, walk(key, e, drop))
			}
			return out
		}
		return v
	}
	v = walk("", v, hiddenObj)
	if files != nil {
		if err := hiddenKeysOf(m, v, keys, files); err != nil {
			return 0, err
		}
		changed = redactLabels(m, v, keys) || changed
	}
	if len(keys) > 0 {
		byKeys = true
		v = walk("", v, byKey)
	}
	if n == 0 && !changed {
		return 0, nil
	}
	if b, err = json.Marshal(v); err != nil {
		return 0, err
	}
	// Into a fresh value of the body's type, so nothing of the old stays.
	pv := reflect.ValueOf(body)
	out := reflect.New(pv.Type().Elem())
	if err := json.Unmarshal(b, out.Interface()); err != nil {
		return 0, err
	}
	pv.Elem().Set(out.Elem())
	return n, nil
}

// hiddenKeysOf adds to keys those named in v, by a key field or in a list
// of strings, that v doesn't place in a file and that files places in a
// hidden one.
func hiddenKeysOf(m *agenthide.Matcher, v any, keys map[string]bool, files keyFiles) error {
	placed, named := map[string]bool{}, map[string]bool{}
	var collect func(key string, v any)
	collect = func(key string, v any) {
		switch t := v.(type) {
		case map[string]any:
			if k, ok := t["key"].(string); ok {
				if f, ok := t["file"].(string); ok && f != "" {
					placed[k] = true
				}
			}
			for f, e := range t {
				if s, ok := e.(string); ok && s != "" && slices.Contains(keyFields, f) {
					named[s] = true
				}
				collect(f, e)
			}
		case []any:
			for _, e := range t {
				if s, ok := e.(string); ok {
					if s != "" && !strings.Contains(key, "file") && !strings.Contains(key, "path") {
						named[s] = true
					}
					continue
				}
				collect(key, e)
			}
		}
	}
	collect("", v)
	var ask []string
	for k := range named {
		if !placed[k] && !keys[k] {
			ask = append(ask, k)
		}
	}
	if len(ask) == 0 {
		return nil
	}
	slices.Sort(ask)
	got, err := files(ask)
	if err != nil {
		return err
	}
	for k, f := range got {
		if f != "" && m.Hidden(f) {
			keys[k] = true
		}
	}
	return nil
}

// redactLabels redacts in v the community labels that may name what m
// hides (keys: hidden nodes). A community's label is the directory most of
// its top members live in, then the names of its first three: it is kept
// when neither is hidden, else it is the directory alone if that isn't,
// else "community N". Labels of communities v doesn't carry (a linked
// community's, an edge end's) are taken from those it does, or redacted.
// It says whether it changed anything.
func redactLabels(m *agenthide.Matcher, v any, keys map[string]bool) bool {
	labels := map[int]string{}
	changed := false
	redacted := func(id int) string { return "community " + strconv.Itoa(id) }
	var communities func(v any)
	communities = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			label, ok1 := t["label"].(string)
			top, ok2 := t["top"].([]any)
			id, ok3 := t["id"].(float64)
			if ok1 && ok2 && ok3 {
				dir, _, _ := strings.Cut(label, ": ")
				named := false
				for i, k := range top {
					if s, ok := k.(string); ok && i < 3 && keys[s] {
						named = true
					}
				}
				dirHidden := dir != "" && dir != "." && m.HiddenDir(dir)
				switch {
				case dirHidden:
					label = redacted(int(id))
				case named:
					label = dir
				}
				if d, ok := t["directory"].(string); ok && d != "" && d != "." && m.HiddenDir(d) {
					t["directory"] = ""
					changed = true
				}
				if label != t["label"] {
					t["label"] = label
					changed = true
				}
				labels[int(id)] = label
			}
			for _, e := range t {
				communities(e)
			}
		case []any:
			for _, e := range t {
				communities(e)
			}
		}
	}
	communities(v)
	var others func(v any)
	others = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			fix := func(labelField, idField string) {
				label, ok1 := t[labelField].(string)
				id, ok2 := t[idField].(float64)
				if !ok1 || !ok2 || label == "" {
					return
				}
				if _, isCommunity := t["top"]; isCommunity && labelField == "label" {
					return
				}
				want, ok := labels[int(id)]
				if !ok {
					want = redacted(int(id))
				}
				if want != label {
					t[labelField] = want
					changed = true
				}
			}
			fix("community_label", "community")
			if _, ok := t["size"]; ok {
				fix("label", "id") // a linked community, or one without its top members
				if d, ok := t["directory"].(string); ok && d != "" && d != "." && m.HiddenDir(d) {
					t["directory"] = ""
					changed = true
				}
			}
			for _, e := range t {
				others(e)
			}
		case []any:
			for _, e := range t {
				others(e)
			}
		}
	}
	others(v)
	return changed
}

// hiddenOps are the reads whose answers name files outside the code
// pages: review comments and the timeline that carries them, check
// annotations and reports, secret findings, coverage, review tiers and
// approval rules (their matched paths), and workflows and their runs (a
// workflow's file). hidePaths filters them for an agent.
var hiddenOps = map[string]bool{
	"listPullReviewComments": true, "listIssueTimeline": true, "listPullReviews": true,
	"listCheckRunAnnotations": true, "listCommitCheckAnnotations": true, "listCheckRunReports": true,
	"listSecretFindings": true, "getPullCoverage": true, "getPullReviewTier": true, "getPullApprovalRules": true,
	"listWorkflows": true, "listWorkflowRuns": true, "getWorkflowRun": true, "getPullStack": true,
}

// hidePaths is the strict middleware that filters hiddenOps' answers
// (dropHiddenJSON). It runs next to the handler, inside the request's
// transaction.
func (s *Server) hidePaths(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	if !hiddenOps[operationID] {
		return f
	}
	return func(ctx context.Context, w http.ResponseWriter, r *http.Request, req any) (any, error) {
		resp, err := f(ctx, w, r, req)
		if err != nil || resp == nil {
			return resp, err
		}
		hid, err := s.hidden(ctx)
		if err != nil || hid == nil {
			return resp, err
		}
		v := reflect.New(reflect.TypeOf(resp))
		v.Elem().Set(reflect.ValueOf(resp))
		if _, err := dropHiddenJSON(hid, v.Interface()); errors.Is(err, errHiddenRoot) {
			return nil, hiddenNotFound()
		} else if err != nil {
			return nil, internalError(err)
		}
		return v.Elem().Interface(), nil
	}
}

// errHiddenRoot is dropHiddenJSON's for a body that is itself about a
// hidden file: a graph node's source, say.
var errHiddenRoot = errors.New("the answer is a hidden file's")

// graphHidden filters a code graph answer for an agent (dropHiddenKeys,
// with files to place the keys it names); one about a hidden file is a
// 404, and op, when its answer is free text (graph-query, a lookup's, the
// report's Markdown, an export) that no filter can read, is refused while
// the repo hides any file.
func graphHidden[B any](m *agenthide.Matcher, op string, body *B, files keyFiles) error {
	if m == nil {
		return nil
	}
	switch op {
	case "graph-query", "graph-lookup", "graph-report-markdown", "graph-export":
		return problem(http.StatusForbidden, "hidden_from_agents",
			"This repository hides files from agents, and this answer is text that can't be filtered. Use the graph's other reads.")
	}
	if l, ok := any(body).(*api.GraphLayout); ok {
		hideLayout(m, l)
	}
	_, err := dropHiddenKeys(m, body, files)
	if errors.Is(err, errHiddenRoot) {
		return hiddenNotFound()
	}
	if err != nil {
		return internalError(err)
	}
	return nil
}

// graphFiles is keyFiles for repo's graph of ref.
func (s *Server) graphFiles(ctx context.Context, repo GraphRepo, ref string) keyFiles {
	return func(keys []string) (map[string]string, error) {
		return s.graph.NodeFiles(ctx, repo, ref, keys)
	}
}

// hideLayout leaves a layout's nodes in hidden files out, and the edges to
// them; edges name nodes by index, so the rest are numbered anew.
func hideLayout(m *agenthide.Matcher, l *api.GraphLayout) {
	at := make([]int, len(l.Nodes))
	nodes := make([]api.GraphLayoutNode, 0, len(l.Nodes))
	for i, n := range l.Nodes {
		at[i] = -1
		if !m.Hidden(n.File) {
			at[i] = len(nodes)
			nodes = append(nodes, n)
		}
	}
	edges := make([]api.GraphLayoutEdge, 0, len(l.Edges))
	for _, e := range l.Edges {
		if e.S < 0 || e.S >= len(at) || e.T < 0 || e.T >= len(at) || at[e.S] < 0 || at[e.T] < 0 {
			continue
		}
		e.S, e.T = at[e.S], at[e.T]
		edges = append(edges, e)
	}
	l.Nodes, l.Edges = nodes, edges
}

// The settings.

func agentHiddenOut(row db.AgentHiddenSettingsRow, repo bool) api.AgentHiddenPaths {
	out := api.AgentHiddenPaths{Patterns: row.Patterns, UpdatedBy: row.UpdatedBy}
	if out.Patterns == nil {
		out.Patterns = []string{}
	}
	if repo {
		out.OrgPatterns = row.OrgPatterns
		if out.OrgPatterns == nil {
			out.OrgPatterns = []string{}
		}
	}
	if len(row.Patterns) > 0 {
		out.UpdatedAt = row.UpdatedAt
	}
	return out
}

func (s *Server) agentHiddenSettings(ctx context.Context, org uuid.UUID, repo *uuid.UUID) (api.AgentHiddenPaths, error) {
	row, err := q(ctx).AgentHiddenSettings(ctx, db.AgentHiddenSettingsParams{Org: org, Repo: repo})
	if err != nil {
		return api.AgentHiddenPaths{}, internalError(err)
	}
	if !row.Ok {
		return api.AgentHiddenPaths{}, notFound()
	}
	return agentHiddenOut(row, repo != nil), nil
}

func (s *Server) setAgentHidden(ctx context.Context, org uuid.UUID, repo *uuid.UUID, in []string) (api.AgentHiddenPaths, error) {
	ps, err := agenthide.Clean(in)
	if err != nil {
		return api.AgentHiddenPaths{}, problem(http.StatusBadRequest, "invalid_request", "Patterns: "+err.Error()+".")
	}
	p, err := q(ctx).SetAgentHiddenPaths(ctx, db.SetAgentHiddenPathsParams{Org: org, Repo: repo, Patterns: ps, At: s.now()})
	if err != nil {
		return api.AgentHiddenPaths{}, internalError(err)
	}
	switch p {
	case "":
	case "agent":
		return api.AgentHiddenPaths{}, problem(http.StatusForbidden, "forbidden", "An agent can't change what is hidden from agents.")
	default:
		return api.AgentHiddenPaths{}, problem(http.StatusForbidden, "forbidden", "You may not change what is hidden from agents here.")
	}
	out, err := s.agentHiddenSettings(ctx, org, repo)
	if err != nil {
		return out, err
	}
	st := stateFrom(ctx)
	if repo != nil {
		st.resource = "repo:" + repo.String()
	} else {
		st.resource = "org:" + org.String()
	}
	st.detail = map[string]any{"patterns": out.Patterns}
	return out, nil
}

func (s *Server) GetOrgAgentHiddenPaths(ctx context.Context, req api.GetOrgAgentHiddenPathsRequestObject) (api.GetOrgAgentHiddenPathsResponseObject, error) {
	org, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.agentHiddenSettings(ctx, org, nil)
	if err != nil {
		return nil, err
	}
	return api.GetOrgAgentHiddenPaths200JSONResponse(out), nil
}

func (s *Server) SetOrgAgentHiddenPaths(ctx context.Context, req api.SetOrgAgentHiddenPathsRequestObject) (api.SetOrgAgentHiddenPathsResponseObject, error) {
	org, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.setAgentHidden(ctx, org, nil, req.Body.Patterns)
	if err != nil {
		return nil, err
	}
	return api.SetOrgAgentHiddenPaths200JSONResponse(out), nil
}

func (s *Server) GetRepoAgentHiddenPaths(ctx context.Context, _ api.GetRepoAgentHiddenPathsRequestObject) (api.GetRepoAgentHiddenPathsResponseObject, error) {
	r := s.repoFrom(ctx)
	rid := s.repoUUID(ctx)
	out, err := s.agentHiddenSettings(ctx, uuid.MustParse(r.OrgID), &rid)
	if err != nil {
		return nil, err
	}
	return api.GetRepoAgentHiddenPaths200JSONResponse(out), nil
}

func (s *Server) SetRepoAgentHiddenPaths(ctx context.Context, req api.SetRepoAgentHiddenPathsRequestObject) (api.SetRepoAgentHiddenPathsResponseObject, error) {
	r := s.repoFrom(ctx)
	rid := s.repoUUID(ctx)
	out, err := s.setAgentHidden(ctx, uuid.MustParse(r.OrgID), &rid, req.Body.Patterns)
	if err != nil {
		return nil, err
	}
	return api.SetRepoAgentHiddenPaths200JSONResponse(out), nil
}

// hideSBOM leaves out of an SBOM, for an agent, the dependencies that
// come only from files hidden from it, and returns the kept ones'
// "ecosystem:name". A dependency is kept when a manifest it lists is not
// hidden, or when a kept one depends on it (a lockfile's transitive
// dependency). The graph doesn't keep which lockfile named a dependency
// that no manifest declares, so one that no kept dependency reaches is
// left out: it may be a hidden lockfile's. Edges keep only kept ends.
func hideSBOM(m *agenthide.Matcher, d *sbom.Doc) map[string]bool {
	if m == nil {
		return nil
	}
	keep := map[string]bool{}
	var todo []string
	for _, dep := range d.Deps {
		for _, f := range dep.Manifests {
			if !m.Hidden(f) {
				keep[dep.Key] = true
				todo = append(todo, dep.Key)
				break
			}
		}
	}
	next := map[string][]string{}
	for _, e := range d.Edges {
		next[e.From] = append(next[e.From], e.To)
	}
	for len(todo) > 0 {
		k := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, to := range next[k] {
			if !keep[to] {
				keep[to] = true
				todo = append(todo, to)
			}
		}
	}
	names := map[string]bool{}
	// Copies: the graph's answer may be shared (a cache, the fake).
	d.Deps = slices.DeleteFunc(slices.Clone(d.Deps), func(dep sbom.Dep) bool {
		if !keep[dep.Key] {
			return true
		}
		names[dep.Ecosystem+":"+dep.Name] = true
		return false
	})
	for i := range d.Deps {
		d.Deps[i].Manifests = slices.DeleteFunc(slices.Clone(d.Deps[i].Manifests), m.Hidden)
	}
	d.Edges = slices.DeleteFunc(slices.Clone(d.Edges), func(e sbom.Edge) bool { return !keep[e.From] || !keep[e.To] })
	return names
}

// ciHidden refuses an agent the logs, summaries or artifacts of a run, in
// a repo that hides files from agents, that isn't its own
// (hagane_agent_ci_hidden): a person's run, or another agent's, can print
// a hidden file. The run is named by its id, or by a job's or an
// artifact's.
func (s *Server) ciHidden(ctx context.Context, run, job, artifact *int64) error {
	p := principalFrom(ctx)
	if p == nil || p.Kind == "user" {
		return nil
	}
	hidden, err := q(ctx).AgentCIHidden(ctx, db.AgentCIHiddenParams{Repo: s.repoUUID(ctx), Run: run, Job: job, Artifact: artifact})
	if err != nil {
		return internalError(err)
	}
	if hidden {
		return problem(http.StatusForbidden, "hidden_from_agents",
			"This repository hides files from agents, and this run isn't yours: its logs and artifacts can show them. Ask a person.")
	}
	return nil
}

// checksHidden are the check runs, of ids, whose output (title, summary,
// text, annotations' messages, reports) an agent is refused
// (hagane_agent_checks_hidden): CI output, as a run's logs are, so only
// of check runs from its own runs, or that it posted itself. None for
// anyone else.
func (s *Server) checksHidden(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	p := principalFrom(ctx)
	if p == nil || p.Kind == "user" || len(ids) == 0 {
		return nil, nil
	}
	got, err := q(ctx).AgentChecksHidden(ctx, db.AgentChecksHiddenParams{Repo: s.repoUUID(ctx), Ids: ids})
	if err != nil {
		return nil, internalError(err)
	}
	out := map[uuid.UUID]bool{}
	for _, id := range got {
		out[id] = true
	}
	return out, nil
}

// checkHidden refuses an agent a check run's annotations or reports when
// its output is hidden from it.
func (s *Server) checkHidden(ctx context.Context, id uuid.UUID) error {
	hid, err := s.checksHidden(ctx, []uuid.UUID{id})
	if err != nil {
		return err
	}
	if hid[id] {
		return problem(http.StatusForbidden, "hidden_from_agents",
			"This repository hides files from agents, and this check run isn't from your run: its output can show them. Ask a person.")
	}
	return nil
}
