package server

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/actions/jobparser"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Workflows (S4 A7): the default branch's workflow files, disabling them,
// and running one by hand (workflow_dispatch). A dispatch is an outbox
// event, workflow.dispatched, which the trigger worker makes the run of,
// as it does for pushes.

// defaultWorkflows are the default branch's workflows, and its tip.
func (s *Server) defaultWorkflows(ctx context.Context) ([]actions.Workflow, string, error) {
	r := s.repoFrom(ctx)
	tip, ok, err := s.git.Branch(ctx, r.key(), r.DefaultBranch)
	if err != nil {
		return nil, "", gitError(err)
	}
	if !ok {
		return nil, "", nil
	}
	wfs, err := s.readWorkflows(ctx, r.key(), tip)
	if err != nil {
		return nil, "", gitError(err)
	}
	return wfs, tip, nil
}

// workflowNamed is the workflow of wfs whose file is file.
func workflowNamed(wfs []actions.Workflow, file string) (actions.Workflow, bool) {
	i := slices.IndexFunc(wfs, func(w actions.Workflow) bool { return path.Base(w.Path) == file })
	if i < 0 {
		return actions.Workflow{}, false
	}
	return wfs[i], true
}

func (s *Server) ListWorkflows(ctx context.Context, _ api.ListWorkflowsRequestObject) (api.ListWorkflowsResponseObject, error) {
	rid := uuid.MustParse(s.repoFrom(ctx).ID)
	wfs, _, err := s.defaultWorkflows(ctx)
	if err != nil {
		return nil, err
	}
	off, err := q(ctx).RepoDisabledWorkflows(ctx, rid)
	if err != nil {
		return nil, internalError(err)
	}
	scheds, err := q(ctx).RepoSchedules(ctx, rid)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.WorkflowPage{Items: []api.Workflow{}}
	for _, wf := range wfs {
		w := api.Workflow{Path: wf.Path, File: path.Base(wf.Path), Name: path.Base(wf.Path), State: api.WorkflowStateActive,
			Schedules: []api.WorkflowSchedule{}}
		if slices.ContainsFunc(off, func(d db.RepoDisabledWorkflowsRow) bool { return d.Workflow == wf.Path }) {
			w.State = api.WorkflowStateDisabled
		}
		for _, sc := range scheds {
			if sc.Workflow == wf.Path {
				w.Schedules = append(w.Schedules, api.WorkflowSchedule{Cron: sc.Cron, NextAt: sc.NextAt})
			}
		}
		parsed, err := jobparser.ReadWorkflow(wf.Content)
		if err != nil {
			w.Error = err.Error()
			out.Items = append(out.Items, w)
			continue
		}
		if parsed.Name != "" {
			w.Name = parsed.Name
		}
		defs, ok, err := actions.Dispatchable(wf.Content)
		switch {
		case err != nil:
			w.Error = err.Error()
		case ok:
			w.Dispatch = api.WorkflowDispatch{Inputs: []api.WorkflowInput{}}
			for _, d := range defs {
				typ := d.Type
				if typ == "" {
					typ = "string"
				}
				w.Dispatch.Inputs = append(w.Dispatch.Inputs, api.WorkflowInput{Name: d.Name, Description: d.Description,
					Type: api.WorkflowInputType(typ), Required: d.Required, Default: d.Default, Options: d.Options})
			}
		}
		out.Items = append(out.Items, w)
	}
	return api.ListWorkflows200JSONResponse(out), nil
}

// setDisabled disables or enables file, when the default branch has it.
func (s *Server) setDisabled(ctx context.Context, file string, disabled bool) error {
	wfs, _, err := s.defaultWorkflows(ctx)
	if err != nil {
		return err
	}
	wf, ok := workflowNamed(wfs, file)
	if !ok {
		return notFound()
	}
	r := s.repoFrom(ctx)
	changed, err := q(ctx).ActionsSetDisabled(ctx, db.ActionsSetDisabledParams{Repo: uuid.MustParse(r.ID), Workflow: wf.Path,
		Disabled: disabled, Now: s.now()})
	if err != nil {
		return internalError(err)
	}
	if changed == "" {
		return notFound() // the middleware checked repo.actions.write; this is belt and braces
	}
	st := stateFrom(ctx)
	st.resource = "workflow:" + r.ID + "/" + wf.Path
	st.detail = map[string]any{"workflow": wf.Path, "changed": changed == "true"}
	return nil
}

func (s *Server) EnableWorkflow(ctx context.Context, req api.EnableWorkflowRequestObject) (api.EnableWorkflowResponseObject, error) {
	if err := s.setDisabled(ctx, req.Workflow, false); err != nil {
		return nil, err
	}
	return api.EnableWorkflow204Response{}, nil
}

func (s *Server) DisableWorkflow(ctx context.Context, req api.DisableWorkflowRequestObject) (api.DisableWorkflowResponseObject, error) {
	if err := s.setDisabled(ctx, req.Workflow, true); err != nil {
		return nil, err
	}
	return api.DisableWorkflow204Response{}, nil
}

func (s *Server) DispatchWorkflow(ctx context.Context, req api.DispatchWorkflowRequestObject) (api.DispatchWorkflowResponseObject, error) {
	r := s.repoFrom(ctx)
	ref := strings.TrimSpace(req.Body.Ref)
	if ref == "" {
		ref = r.DefaultBranch
	}
	full, sha, err := s.resolveRef(ctx, ref)
	if err != nil {
		return nil, err
	}
	wfs, err := s.readWorkflows(ctx, r.key(), sha)
	if err != nil {
		return nil, gitError(err)
	}
	wf, ok := workflowNamed(wfs, req.Workflow)
	if !ok {
		return nil, notFound()
	}
	off, err := q(ctx).RepoDisabledWorkflows(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return nil, internalError(err)
	}
	if slices.ContainsFunc(off, func(d db.RepoDisabledWorkflowsRow) bool { return d.Workflow == wf.Path }) {
		return nil, problem(http.StatusConflict, "workflow_disabled", "The workflow is disabled.")
	}
	defs, ok, err := actions.Dispatchable(wf.Content)
	if err != nil {
		return nil, invalid("workflow", "the workflow doesn't parse: "+err.Error())
	}
	if !ok {
		return nil, invalid("workflow", "the workflow has no workflow_dispatch trigger")
	}
	inputs, err := actions.CheckInputs(defs, req.Body.Inputs)
	if errors.Is(err, actions.ErrInputs) {
		return nil, invalid("inputs", err.Error())
	}
	if err != nil {
		return nil, internalError(err)
	}
	emit(ctx, "workflow.dispatched", "repo.actions.read", map[string]any{"workflow": wf.Path, "ref": full, "sha": sha,
		"inputs": inputs})
	st := stateFrom(ctx)
	st.resource = "workflow:" + r.ID + "/" + wf.Path
	st.detail = map[string]any{"workflow": wf.Path, "ref": full, "sha": sha, "inputs": inputs}
	return api.DispatchWorkflow204Response{}, nil
}

// resolveRef is ref (a branch or tag, by name or in full) as a full ref
// and its commit.
func (s *Server) resolveRef(ctx context.Context, ref string) (string, string, error) {
	r := s.repoFrom(ctx)
	branch, isBranch := strings.CutPrefix(ref, "refs/heads/")
	tag, isTag := strings.CutPrefix(ref, "refs/tags/")
	if !isBranch && !isTag {
		if strings.HasPrefix(ref, "refs/") {
			return "", "", invalid("ref", "not a branch or tag: "+ref)
		}
		branch, tag = ref, ref
	}
	if !isTag {
		sha, ok, err := s.git.Branch(ctx, r.key(), branch)
		if err != nil {
			return "", "", gitError(err)
		}
		if ok {
			return "refs/heads/" + branch, sha, nil
		}
	}
	if !isBranch {
		sha, ok, err := s.git.Ref(ctx, r.key(), "refs/tags/"+tag)
		if err != nil {
			return "", "", gitError(err)
		}
		if ok {
			return "refs/tags/" + tag, sha, nil
		}
	}
	return "", "", invalid("ref", "no branch or tag "+ref)
}
