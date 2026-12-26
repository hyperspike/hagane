package server

import (
	"cmp"
	"context"
	"slices"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/store/db"
)

// GitLab's epics (00203) are a group's. The repo chosen for them takes
// them as issues of type Epic, numbered after its issues and merge
// requests, oldest first; their child epics and their issues are their
// sub-issues. Their comments, events and reactions aren't brought.

const inEpics = "e"

// takesEpics says whether the repo takes its group's epics, once.
func (g *gitlabRepo) takesEpics(ctx context.Context) (bool, error) {
	if g.epicsKnown {
		return g.epics, nil
	}
	ok, err := g.q.ImportTakesEpics(ctx, db.ImportTakesEpicsParams{ID: g.c.ID, Lease: g.c.Lease})
	if err != nil {
		return false, err
	}
	g.epics, g.epicsKnown = ok, true
	return ok, nil
}

// groupEpics are the group's epics, oldest first, read once; none when
// the repo doesn't take them or the group has none to give.
func (g *gitlabRepo) groupEpics(ctx context.Context) ([]gitlab.Epic, error) {
	if g.epicList != nil {
		return g.epicList, nil
	}
	takes, err := g.takesEpics(ctx)
	if err != nil || !takes {
		return nil, err
	}
	es, err := g.r.Client.GroupEpics(ctx, gitlabGroup(g.at.Project))
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(es, func(a, b gitlab.Epic) int { return cmp.Or(a.Created.Compare(b.Created), cmp.Compare(a.IID, b.IID)) })
	g.epicList = append([]gitlab.Epic{}, es...)
	return g.epicList, nil
}

// epicItems are the epics to be numbered, after everything else.
func (g *gitlabRepo) epicItems(ctx context.Context) ([]gitlab.Item, error) {
	es, err := g.groupEpics(ctx)
	out := make([]gitlab.Item, len(es))
	for i, e := range es {
		out[i] = gitlab.Item{Key: gitlab.Key{Epic: true, IID: e.IID}, Created: e.Created}
	}
	return out, err
}

// epicNumbers says the number here of each epic, by its iid, giving one
// to any made since the numbering.
func (g *gitlabRepo) epicNumbers(ctx context.Context, es []gitlab.Epic) (map[int64]int64, error) {
	read := func() (map[int64]int64, error) {
		rows, err := g.q.ImportEpics(ctx, db.ImportEpicsParams{ID: g.c.ID, Lease: g.c.Lease})
		out := map[int64]int64{}
		for _, r := range rows {
			out[r.Iid] = r.Number
		}
		return out, err
	}
	have, err := read()
	if err != nil {
		return nil, err
	}
	var missing []gitlab.Item
	for _, e := range es {
		if have[e.IID] == 0 {
			missing = append(missing, gitlab.Item{Key: gitlab.Key{Epic: true, IID: e.IID}, Created: e.Created})
		}
	}
	if len(missing) == 0 {
		return have, nil
	}
	if err := g.give(ctx, missing, false); err != nil {
		return nil, err
	}
	return read()
}

// epicIssues are the group's epics as issues here.
func (g *gitlabRepo) epicIssues(ctx context.Context) ([]importer.Issue, error) {
	es, err := g.groupEpics(ctx)
	if err != nil || len(es) == 0 {
		return nil, err
	}
	numbers, err := g.epicNumbers(ctx, es)
	if err != nil {
		return nil, err
	}
	out := make([]importer.Issue, 0, len(es))
	for _, e := range es {
		out = append(out, g.epicIssue(e, numbers[e.IID]))
	}
	return out, nil
}

func (g *gitlabRepo) epicIssue(e gitlab.Epic, number int64) importer.Issue {
	i := e.Issue(number)
	i.Node = gitlabNode(gitlab.Key{Epic: true, IID: e.IID})
	// Read for its children, which only asking says.
	i.Plan.SubIssues = 1
	return i
}

// epic reads one epic, by its number here.
func (g *gitlabRepo) epic(ctx context.Context, k gitlab.Key, number int64) (importer.Issue, error) {
	e, err := g.r.Client.Epic(ctx, gitlabGroup(g.at.Project), k.IID)
	if err != nil {
		return importer.Issue{}, err
	}
	return g.epicIssue(e, number), nil
}

// epicRelations are an epic's children: its child epics, by their numbers
// here, and its issues, by their iids in their projects.
func (g *gitlabRepo) epicRelations(ctx context.Context, k gitlab.Key, number int64) (importer.Relations, error) {
	r := importer.Relations{Number: number, Children: []importer.IssueRef{}}
	group := gitlabGroup(g.at.Project)
	e, err := g.r.Client.Epic(ctx, group, k.IID)
	if err != nil {
		return r, err
	}
	es, err := g.groupEpics(ctx)
	if err != nil {
		return r, err
	}
	numbers, err := g.epicNumbers(ctx, es)
	if err != nil {
		return r, err
	}
	for _, c := range es {
		if c.ParentID != nil && *c.ParentID == e.ID && numbers[c.IID] != 0 {
			r.Children = append(r.Children, importer.IssueRef{Number: numbers[c.IID]})
		}
	}
	is, err := g.r.Client.EpicIssues(ctx, group, k.IID, g.at.Project)
	if err != nil {
		return r, err
	}
	for _, x := range is {
		r.Children = append(r.Children, importer.IssueRef{Repo: x.Repo, IID: x.Number})
	}
	return r, nil
}
