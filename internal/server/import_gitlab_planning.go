package server

import (
	"context"
	"net/http"
	"strconv"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
)

// GitLab's planning (PL7), as the planning phase asks for it. Nothing
// makes a gitlabRepo yet: GitLab's import (M5) isn't wired into the
// worker, and this comes with it. Epics, which are a group's, come to the
// repo chosen for them (import_gitlab_epics.go).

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

// Relations reads an issue's work item. What it names is said by iid,
// with its project's path ("" for this one's): the import says, from the
// numbers it gave, which issue here each is, as it does for the import's
// other repos and those an earlier import brought.
func (g *gitlabRepo) Relations(ctx context.Context, number int64, _, _ bool) (importer.Relations, error) {
	k, err := g.was(ctx, number)
	if err != nil {
		return importer.Relations{}, err
	}
	if k.Epic {
		r, err := g.epicRelations(ctx, k, number)
		if err != nil {
			return r, err
		}
		for i, x := range r.Children { // by number already, for its own epics
			if x.IID == 0 {
				r.Children[i] = importer.IssueRef{Number: x.Number}
			}
		}
		return r, nil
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
	byIID := func(x importer.IssueRef) importer.IssueRef {
		return importer.IssueRef{Repo: x.Repo, IID: x.Number, Pull: x.Pull}
	}
	for _, l := range []*[]importer.IssueRef{&r.Children, &r.BlockedBy, &r.Blocking, &r.Related} {
		for i := range *l {
			(*l)[i] = byIID((*l)[i])
		}
	}
	if r.Parent != nil {
		p := byIID(*r.Parent)
		r.Parent = &p
	}
	return r, nil
}

// ProjectsOf: a project's boards, and its statuses and iterations, are
// projects of the repo's own, found once. Their ids name the repo, so that
// two repos of an import don't share one.
func (g *gitlabRepo) ProjectsOf(ctx context.Context, nodes []string) ([]string, []string, error) {
	if nodes != nil {
		return nil, nil, nil
	}
	bs, err := g.r.Boards(ctx)
	if gitlabPlanless(err) {
		bs, err = nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	ids := []string{g.planID()}
	for _, b := range bs {
		ids = append(ids, g.boardID(b.ID))
	}
	return ids, nil, nil
}

func (g *gitlabRepo) planID() string { return "plan:" + g.at.Project }

func (g *gitlabRepo) boardID(id int64) string {
	return "board:" + g.at.Project + ":" + strconv.FormatInt(id, 10)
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
		for _, i := range is {
			out = append(out, gitlab.Card{IID: i.Number, Path: g.at.Project, Labels: i.Labels, Closed: i.Closed, Work: by[i.Number]})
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
	if id == g.planID() {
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
		if g.boardID(b.ID) == id {
			p := gitlab.BoardProject(g.at.Project, b, left)
			p.ID, p.LeftOut = id, left
			return p, gitlab.BoardItems(p, cs), nil
		}
	}
	return importer.Project{}, nil, &importer.Error{Forge: "GitLab", Status: http.StatusNotFound, Message: "the board is gone"}
}

// ProjectItems are all on one page. Their refs are to the repo's own, by
// iid, as Relations' are.
func (g *gitlabRepo) ProjectItems(ctx context.Context, id, _ string) ([]importer.ProjectItem, string, error) {
	_, items, err := g.board(ctx, id)
	for k := range items {
		items[k].Issue = &importer.IssueRef{IID: items[k].Issue.Number}
	}
	return items, "", err
}
