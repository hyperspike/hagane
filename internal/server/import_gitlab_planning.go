package server

import (
	"cmp"
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
)

// GitLab's planning (PL7), as the planning phase asks for it. Nothing
// makes a gitlabRepo yet: GitLab's import (M5) isn't wired into the
// worker, and this comes with it. Epics, which are a group's, wait for
// that too: they need a repo chosen for them, and numbers there.

var _ importForge = (*gitlabRepo)(nil)

// gitlabPlanless says GitLab has no work items to say: an old GitLab, or
// GraphQL turned off.
func gitlabPlanless(err error) bool {
	switch importer.Status(err) {
	case http.StatusNotFound, http.StatusForbidden, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

// plans gives a page of issues what their work items say, by their iids
// there (before here renumbers them). An old GitLab says nothing.
func (g *gitlabRepo) plans(ctx context.Context, is []importer.Issue) error {
	var iids []int64
	for _, i := range is {
		if !i.Pull {
			iids = append(iids, i.Number)
		}
	}
	if len(iids) == 0 {
		return nil
	}
	ws, err := g.r.Client.WorkItems(ctx, g.at.Project, iids)
	if gitlabPlanless(err) {
		return nil
	}
	if err != nil {
		return err
	}
	by := map[int64]gitlab.WorkItem{}
	for _, w := range ws {
		by[w.IID] = w
	}
	for k, i := range is {
		if w, ok := by[i.Number]; ok && !i.Pull {
			is[k].Plan = w.Plan(map[string]int{})
		}
	}
	return nil
}

// IssueFields: GitLab's custom fields come with their values, and weight
// is Effort.
func (g *gitlabRepo) IssueFields(context.Context) ([]importer.IssueField, error) {
	return gitlab.Fields(nil, map[string]int{}), nil
}

// Relations reads an issue's work item, and says what it names by the
// numbers here. One that has none here is number 0, which isn't here.
func (g *gitlabRepo) Relations(ctx context.Context, number int64, _, _ bool) (importer.Relations, error) {
	k, err := g.was(ctx, number)
	if err != nil {
		return importer.Relations{}, err
	}
	ws, err := g.r.Client.WorkItems(ctx, g.at.Project, []int64{k.IID})
	if gitlabPlanless(err) {
		return importer.Relations{Number: number}, nil
	}
	if err != nil {
		return importer.Relations{}, err
	}
	if len(ws) == 0 {
		return importer.Relations{}, &importer.Error{Forge: "GitLab", Status: http.StatusNotFound, Message: "the issue is gone"}
	}
	r := ws[0].Relations(g.at.Project)
	r.Number = number
	lists := []*[]importer.IssueRef{&r.Children, &r.BlockedBy, &r.Blocking, &r.Related}
	var ts []gitlab.Target
	for _, l := range lists {
		for _, x := range *l {
			ts = append(ts, g.target(x))
		}
	}
	if r.Parent != nil {
		ts = append(ts, g.target(*r.Parent))
	}
	names, own, err := g.lookup(ctx, ts)
	if err != nil {
		return importer.Relations{}, err
	}
	n := 0
	here := func(x importer.IssueRef) importer.IssueRef {
		defer func() { n++ }()
		if own[n] > 0 {
			return importer.IssueRef{Number: own[n]}
		}
		_, num, _ := strings.Cut(names[n], "#")
		v, _ := strconv.ParseInt(num, 10, 64)
		return importer.IssueRef{Repo: x.Repo, Number: v}
	}
	for _, l := range lists {
		for i := range *l {
			(*l)[i] = here((*l)[i])
		}
	}
	if r.Parent != nil {
		p := here(*r.Parent)
		r.Parent = &p
	}
	return r, nil
}

func (g *gitlabRepo) target(x importer.IssueRef) gitlab.Target {
	return gitlab.Target{Project: cmp.Or(x.Repo, g.at.Project), Key: gitlab.Key{IID: x.Number}}
}

// ProjectsOf: a project's boards, and its statuses and iterations, are
// projects of the repo's own, found once.
func (g *gitlabRepo) ProjectsOf(ctx context.Context, nodes []string) ([]string, error) {
	if nodes != nil {
		return nil, nil
	}
	bs, err := g.r.Boards(ctx)
	if gitlabPlanless(err) {
		bs, err = nil, nil
	}
	if err != nil {
		return nil, err
	}
	ids := []string{"plan"}
	for _, b := range bs {
		ids = append(ids, "board:"+strconv.FormatInt(b.ID, 10))
	}
	return ids, nil
}

// cards are the repo's issues, as projects take them: by their numbers
// here, and with their work items.
func (g *gitlabRepo) cards(ctx context.Context) ([]gitlab.Card, error) {
	var out []gitlab.Card
	for next := ""; ; {
		is, after, err := g.r.IssuesPage(ctx, false, next)
		if err != nil {
			return nil, err
		}
		iids := make([]int64, len(is))
		for k, i := range is {
			iids[k] = i.Number
		}
		ws, err := g.r.Client.WorkItems(ctx, g.at.Project, iids)
		if err != nil && !gitlabPlanless(err) {
			return nil, err
		}
		by := map[int64]*gitlab.WorkItem{}
		for k := range ws {
			by[ws[k].IID] = &ws[k]
		}
		iss := append([]importer.Issue{}, is...)
		if err := g.here(ctx, iss); err != nil {
			return nil, err
		}
		for k, i := range is {
			out = append(out, gitlab.Card{IID: iss[k].Number, Path: g.at.Project, Labels: i.Labels, Closed: i.Closed, Work: by[i.Number]})
		}
		if next = after; next == "" {
			return out, nil
		}
	}
}

func (g *gitlabRepo) Project(ctx context.Context, id string) (importer.Project, error) {
	p, _, err := g.board(ctx, id)
	return p, err
}

func (g *gitlabRepo) board(ctx context.Context, id string) (importer.Project, []importer.ProjectItem, error) {
	cs, err := g.cards(ctx)
	if err != nil {
		return importer.Project{}, nil, err
	}
	left := map[string]int{}
	if id == "plan" {
		// The statuses are those the issues have, as GitLab lists no
		// project's own.
		var ss []gitlab.Status
		seen := map[string]bool{}
		for _, c := range cs {
			if c.Work != nil && c.Work.Status != nil && !seen[c.Work.Status.ID] {
				seen[c.Work.Status.ID] = true
				ss = append(ss, *c.Work.Status)
			}
		}
		p, items := gitlab.PlanProject(g.at.Project, ss, cs, left)
		p.ID, p.LeftOut = id, left
		return p, items, nil
	}
	bs, err := g.r.Boards(ctx)
	if err != nil {
		return importer.Project{}, nil, err
	}
	for _, b := range bs {
		if "board:"+strconv.FormatInt(b.ID, 10) == id {
			p := gitlab.BoardProject(g.at.Project, b, left)
			p.ID, p.LeftOut = id, left
			return p, gitlab.BoardItems(p, cs), nil
		}
	}
	return importer.Project{}, nil, &importer.Error{Forge: "GitLab", Status: http.StatusNotFound, Message: "the board is gone"}
}

// ProjectItems are all on one page. Their refs are to the repo's own.
func (g *gitlabRepo) ProjectItems(ctx context.Context, id, _ string) ([]importer.ProjectItem, string, error) {
	_, items, err := g.board(ctx, id)
	for k := range items {
		items[k].Issue.Repo = ""
	}
	return items, "", err
}
