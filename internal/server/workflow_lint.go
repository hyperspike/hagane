package server

import (
	"context"
	"errors"
	"path"
	"slices"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/api"
)

// errNoCommit leaves a call unchecked: there's no commit to read it at.
var errNoCommit = errors.New("no commit")

// LintWorkflow checks a workflow before it's pushed (docs/design/daily-use.md
// §5): actions.Lint, with the calls it makes read as a run at ref would
// read them, and the workflow directory ref has.
func (s *Server) LintWorkflow(ctx context.Context, req api.LintWorkflowRequestObject) (api.LintWorkflowResponseObject, error) {
	b := req.Body
	if b == nil {
		return nil, invalid("body", "a path and content are required")
	}
	if len(b.Content) > actions.MaxWorkflowSize || !utf8.ValidString(b.Content) {
		return nil, invalid("content", "a workflow is UTF-8 text, at most 256 KiB")
	}
	// The checkout's own: ./ calls read these first, and they say which
	// workflow directory there will be.
	local, dirs := map[string][]byte{}, []string{path.Dir(b.Path)}
	for _, f := range b.Workflows {
		if len(f.Content) > actions.MaxWorkflowSize || !utf8.ValidString(f.Content) {
			return nil, invalid("workflows", f.Path+" isn't UTF-8 text of at most 256 KiB")
		}
		local[path.Clean(f.Path)] = []byte(f.Content)
		dirs = append(dirs, path.Dir(path.Clean(f.Path)))
	}
	local[path.Clean(b.Path)] = []byte(b.Content)
	r := s.repoFrom(ctx)
	ref := b.Ref
	if ref == "" {
		ref = r.DefaultBranch
	}
	sha, full, err := s.workflowRef(ctx, r.key(), ref)
	if err != nil {
		return nil, gitError(err)
	}
	if sha == "" && b.Ref != "" {
		return nil, invalid("ref", "there's no branch, tag or commit "+b.Ref)
	}
	o := actions.LintOptions{}
	if len(b.Workflows) > 0 {
		for _, d := range actions.WorkflowDirs {
			if slices.Contains(dirs, d) {
				o.Dir = d
				break
			}
		}
	} else if sha != "" {
		if o.Dir, err = s.workflowDir(ctx, r.key(), sha); err != nil {
			return nil, gitError(err)
		}
	}
	at := callFrame{repo: uuid.MustParse(r.ID), key: r.key(), name: r.Owner + "/" + r.Name, sha: sha, ref: full}
	o.Called = func(uses string) ([]byte, error) {
		if u, err := actions.ParseUses(uses); err == nil && u.Kind == jobparser.UsesKindLocalSameRepo {
			if body, ok := local[u.Path]; ok {
				return body, nil
			}
			if len(b.Workflows) > 0 && slices.Contains(actions.WorkflowDirs, path.Dir(u.Path)) {
				return nil, actions.CallErrorf("uses: %s: there's no %s in the workflows given", uses, u.Path)
			}
		}
		if sha == "" {
			return nil, errNoCommit
		}
		w, err := s.readCalled(ctx, at.repo, r.Visibility, at, uses)
		return w.Body, err
	}
	out := api.WorkflowLint{Problems: []api.WorkflowProblem{}}
	for _, p := range actions.Lint(b.Path, []byte(b.Content), o) {
		out.Problems = append(out.Problems, api.WorkflowProblem{Line: p.Line, Column: p.Column, Severity: api.WorkflowProblemSeverity(p.Severity),
			Rule: p.Rule, Message: p.Message})
	}
	st := stateFrom(ctx)
	st.detail = map[string]any{"path": b.Path, "ref": full, "problems": len(out.Problems)}
	return api.LintWorkflow200JSONResponse(out), nil
}

// workflowDir is the workflow directory Hagane reads at commit: the first
// of actions.WorkflowDirs there is, or "".
func (s *Server) workflowDir(ctx context.Context, key RepoKey, commit string) (string, error) {
	for _, dir := range actions.WorkflowDirs {
		_, _, err := s.git.TreeView(ctx, key, commit, dir, "", 1, false)
		switch {
		case isNotFound(err):
			continue
		case err != nil:
			return "", err
		}
		return dir, nil
	}
	return "", nil
}
