package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/agenthide"
	"github.com/hyperspike/hagane/internal/api"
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

// dropHiddenJSON removes, anywhere in v (a JSON-shaped response), every
// object whose file or path field is hidden, and then every object that
// names, by key, src, dst or node, a node of a hidden file it removed: a
// graph's edges to them, say. It returns how many objects it removed.
func dropHiddenJSON(m *agenthide.Matcher, body any) (int, error) {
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
		for _, f := range []string{"key", "src", "dst", "node"} {
			if k, ok := o[f].(string); ok && keys[k] {
				return true
			}
		}
		return false
	}
	if o, ok := v.(map[string]any); ok && hiddenObj(o) {
		return 0, errHiddenRoot
	}
	n := 0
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
				if p, ok := e.(string); ok && pathList(key) && m.Hidden(p) {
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
	if len(keys) > 0 {
		v = walk("", v, byKey)
	}
	if n == 0 {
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

// graphHidden filters a code graph answer for an agent (dropHiddenJSON);
// one about a hidden file is a 404, and op, when its answer is free text
// (graph-query, the report's Markdown, an export) that no filter can
// read, is refused while the repo hides any file.
func graphHidden[B any](m *agenthide.Matcher, op string, body *B) error {
	if m == nil {
		return nil
	}
	if op == "graph-query" || op == "graph-report-markdown" || op == "graph-export" {
		return problem(http.StatusForbidden, "hidden_from_agents",
			"This repository hides files from agents, and this answer is text that can't be filtered. Use the graph's other reads.")
	}
	_, err := dropHiddenJSON(m, body)
	if errors.Is(err, errHiddenRoot) {
		return hiddenNotFound()
	}
	if err != nil {
		return internalError(err)
	}
	return nil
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
