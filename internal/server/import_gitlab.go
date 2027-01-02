package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/store/db"
)

// A project on GitLab (docs/design/importers.md §4): its issues and merge
// requests are numbered in one sequence before anything of it is written,
// and what a text names is said by the numbers here.

const (
	importNumbered = 5000             // numbers given at once
	importWait     = 20 * time.Second // for the other repos' numbers
	importOneByOne = 20               // read one by one, and written together
)

type gitlabRepo struct {
	*importJob
	r                  *gitlab.Reader
	at                 gitlab.Place
	noIssues, noMerges bool // turned off there
	epics, epicsKnown  bool // whether it takes its group's epics
	epicList           []gitlab.Epic
}

// The two listings, one after the other, as a cursor has them.
const (
	inIssues = "i"
	inMerges = "m"
)

func gitlabNode(k gitlab.Key) string {
	if k.Epic {
		return inEpics + strconv.FormatInt(k.IID, 10)
	}
	if k.Merge {
		return inMerges + strconv.FormatInt(k.IID, 10)
	}
	return inIssues + strconv.FormatInt(k.IID, 10)
}

func gitlabKey(node string) (gitlab.Key, error) {
	if len(node) > 1 {
		if n, err := strconv.ParseInt(node[1:], 10, 64); err == nil && n > 0 {
			return gitlab.Key{Merge: node[:1] == inMerges, Epic: node[:1] == inEpics, IID: n}, nil
		}
	}
	return gitlab.Key{}, fmt.Errorf("%q names nothing on GitLab", node)
}

// number gives every issue and merge request a number, and then waits for
// the import's other repos to have theirs.
func (g *gitlabRepo) number(ctx context.Context) error {
	var items []gitlab.Item
	for _, merge := range []bool{false, true} {
		if merge && g.noMerges || !merge && g.noIssues {
			continue
		}
		for next := ""; ; {
			is, after, err := g.r.IssuesPage(ctx, merge, next)
			if err != nil {
				return err
			}
			for _, i := range is {
				items = append(items, gitlab.Item{Key: gitlab.Key{Merge: merge, IID: i.Number}, Created: i.Created})
			}
			if next = after; next == "" {
				break
			}
		}
	}
	gitlab.Order(items)
	epics, err := g.epicItems(ctx)
	if err != nil {
		return err
	}
	items = append(items, epics...)
	for {
		n := min(len(items), importNumbered)
		if err := g.give(ctx, items[:n], n == len(items)); err != nil {
			return err
		}
		if items = items[n:]; len(items) == 0 {
			return nil
		}
	}
}

func (g *gitlabRepo) give(ctx context.Context, items []gitlab.Item, done bool) error {
	type row struct {
		Merge bool  `json:"merge"`
		Epic  bool  `json:"epic"`
		IID   int64 `json:"iid"`
	}
	rows := make([]row, len(items))
	for i, x := range items {
		rows[i] = row{x.Merge, x.Epic, x.IID}
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return held(g.q.ImportNumber(ctx, db.ImportNumberParams{ID: g.c.ID, Lease: g.c.Lease, Rows: b, Done: done}))
}

// waits says, by an error, that another repo of the import has no numbers
// yet: what a text here says of it would come out wrong.
func (g *gitlabRepo) waits(ctx context.Context) error {
	waits, err := g.q.ImportUnnumbered(ctx, db.ImportUnnumberedParams{ID: g.c.ID, Lease: g.c.Lease})
	if err == nil && waits {
		err = importLater{at: g.s.now().Add(importWait)}
	}
	return err
}

// lookup says what each is called here, "" for one that isn't: "#31", or
// "acme/tools#31" in another repo of the import. own is its number, in
// this one.
func (g *gitlabRepo) lookup(ctx context.Context, ts []gitlab.Target) (names []string, own []int64, err error) {
	names, own = make([]string, len(ts)), make([]int64, len(ts))
	if len(ts) == 0 {
		return names, own, nil
	}
	p := db.ImportLookupParams{ID: g.c.ID, Lease: g.c.Lease}
	for _, t := range ts {
		p.Sources, p.Merges, p.Iids = append(p.Sources, t.Project), append(p.Merges, t.Merge), append(p.Iids, t.IID)
	}
	rows, err := g.q.ImportLookup(ctx, p)
	for _, r := range rows {
		if r.Own {
			names[r.Ord-1], own[r.Ord-1] = fmt.Sprintf("#%d", r.Number), r.Number
		} else {
			names[r.Ord-1] = fmt.Sprintf("%s#%d", r.Name, r.Number)
		}
	}
	return names, own, err
}

// was is the issue or merge request that has the number here.
func (g *gitlabRepo) was(ctx context.Context, number int64) (gitlab.Key, error) {
	rows, err := g.q.ImportWas(ctx, db.ImportWasParams{ID: g.c.ID, Lease: g.c.Lease, Number: number})
	if err == nil && len(rows) == 0 {
		err = fmt.Errorf("nothing on GitLab has become #%d", number)
	}
	if err != nil {
		return gitlab.Key{}, err
	}
	return gitlab.Key{Merge: rows[0].Merge, Epic: rows[0].Epic, IID: rows[0].Iid}, nil
}

func (g *gitlabRepo) Name() string { return "GitLab" }

// There is asked before what GitLab doesn't show is taken as deleted. It
// hides confidential issues in the same way from a role that is too low,
// so with one nothing can be told.
func (g *gitlabRepo) There(ctx context.Context) error {
	p, err := g.r.Client.Project(ctx, g.at.Project)
	if err == nil && p.Access() < gitlab.Planner {
		err = importFatal("GitLab no longer shows something that came before, and the connection's role there is too low to tell whether it was deleted or is confidential. Give it Planner or above, and try again.")
	}
	return err
}

func (g *gitlabRepo) Counts(ctx context.Context) (n importer.Counts, err error) {
	if !g.noIssues {
		if n.Issues, err = g.r.Count(ctx, false); err != nil {
			return n, err
		}
	}
	if !g.noMerges {
		if n.Pulls, err = g.r.Count(ctx, true); err != nil {
			return n, err
		}
	}
	es, err := g.groupEpics(ctx)
	n.Issues += len(es)
	return n, err
}

// Labels says a scoped one, a::b, as it is said here: a/b.
func (g *gitlabRepo) Labels(ctx context.Context) ([]importer.Label, error) {
	ls, err := g.r.Labels(ctx)
	for i, l := range ls {
		ls[i].Name, ls[i].Exclusive = scopedLabel(l.Name)
	}
	return ls, err
}

// scopedLabel: only the last "::" makes a scope there, and the last "/"
// here, so that a "/" after it would move the scope.
func scopedLabel(s string) (name string, scoped bool) {
	i := strings.LastIndex(s, "::")
	if i <= 0 || i+2 == len(s) {
		return s, false
	}
	return s[:i] + "/" + strings.ReplaceAll(s[i+2:], "/", "-"), true
}

func (g *gitlabRepo) Milestones(ctx context.Context) ([]importer.Milestone, error) {
	return g.r.Milestones(ctx)
}

// here makes issues as GitLab has them ones with their numbers here.
func (g *gitlabRepo) here(ctx context.Context, is []importer.Issue) error {
	ts, missing := make([]gitlab.Target, len(is)), []gitlab.Item{}
	for i, x := range is {
		ts[i] = gitlab.Target{Project: g.at.Project, Key: gitlab.Key{Merge: x.Pull, IID: x.Number}}
	}
	_, own, err := g.lookup(ctx, ts)
	if err != nil {
		return err
	}
	for i, n := range own {
		if n == 0 { // made since they were numbered
			missing = append(missing, gitlab.Item{Key: ts[i].Key, Created: is[i].Created}) // #nosec G602 -- lookup gives own one entry per target, and ts has one per issue
		}
	}
	if len(missing) > 0 {
		gitlab.Order(missing)
		if err := g.give(ctx, missing, false); err != nil {
			return err
		}
		if _, own, err = g.lookup(ctx, ts); err != nil {
			return err
		}
	}
	for i, n := range own {
		if n == 0 {
			return errImportLost
		}
		// GitLab doesn't say here how many reactions it has, so all are asked.
		is[i].Number, is[i].Node, is[i].Reactions = n, gitlabNode(ts[i].Key), 1 // #nosec G602 -- lookup gives own one entry per target, and ts has one per issue
	}
	return nil
}

func (g *gitlabRepo) IssuesPage(ctx context.Context, next string) ([]importer.Issue, string, error) {
	in, rest := inIssues, ""
	if next != "" {
		in, rest = next[:1], next[1:]
	}
	if in == inIssues && g.noIssues {
		in, rest = inMerges, ""
	}
	if in == inMerges && g.noMerges {
		in, rest = inEpics, ""
	}
	if in == inEpics {
		is, err := g.epicIssues(ctx)
		return is, "", err
	}
	is, after, err := g.r.IssuesPage(ctx, in == inMerges, rest)
	if err != nil {
		return nil, "", err
	}
	if err := g.plans(ctx, is); err != nil {
		return nil, "", err
	}
	if err := g.here(ctx, is); err != nil {
		return nil, "", err
	}
	switch {
	case after != "":
		after = in + after
	case in == inIssues:
		after = inMerges
	case in == inMerges:
		after = inEpics
	}
	return is, after, nil
}

func (g *gitlabRepo) Issue(ctx context.Context, number int64) (importer.Issue, error) {
	k, err := g.was(ctx, number)
	if err != nil {
		return importer.Issue{}, err
	}
	if k.Epic {
		return g.epic(ctx, k, number)
	}
	i, err := g.r.Issue(ctx, k)
	if err != nil {
		return i, err
	}
	is := []importer.Issue{i}
	err = g.here(ctx, is)
	return is[0], err
}

func (g *gitlabRepo) CommentsPage(context.Context, string) ([]importer.Comment, string, bool, error) {
	return nil, "", false, nil
}

func (g *gitlabRepo) Comments(ctx context.Context, number int64) ([]importer.Comment, int, error) {
	k, err := g.was(ctx, number)
	if err != nil || k.Epic {
		return nil, 0, err
	}
	t, err := g.r.Talk(ctx, k)
	return t.Comments, t.Internal, err
}

func (g *gitlabRepo) Pulls(ctx context.Context, nodes []string) ([]*importer.Pull, error) {
	out := make([]*importer.Pull, len(nodes))
	for i, n := range nodes {
		k, err := gitlabKey(n)
		if err != nil {
			return nil, err
		}
		p, err := g.r.Pull(ctx, k.IID)
		if err == nil {
			var t gitlab.Talk
			t, err = g.r.Talk(ctx, k)
			p.Threads = t.Threads
		}
		if importer.Status(err) == http.StatusNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[i] = &p
	}
	return out, nil
}

func (g *gitlabRepo) Timelines(ctx context.Context, nodes []string) ([][]importer.Event, error) {
	out, ids := make([][]importer.Event, len(nodes)), []string{}
	for i, n := range nodes {
		k, err := gitlabKey(n)
		if err != nil {
			return nil, err
		}
		if k.Epic {
			continue
		}
		es, err := g.r.Events(ctx, k)
		if err != nil && importer.Status(err) != http.StatusNotFound {
			return nil, err
		}
		for j, e := range es {
			if e.CloserPull != "" {
				ids = append(ids, e.CloserPull)
			}
			if e.Label != "" {
				es[j].Label, _ = scopedLabel(e.Label)
			}
		}
		out[i] = es
	}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := g.q.ImportByID(ctx, db.ImportByIDParams{ID: g.c.ID, Lease: g.c.Lease, Ids: ids})
	if err != nil {
		return nil, err
	}
	numbers := map[string]int64{}
	for _, r := range rows {
		numbers[r.SourceID] = r.Number
	}
	for _, es := range out {
		for j := range es { // one of another project has none
			es[j].CloserNumber = numbers[es[j].CloserPull]
		}
	}
	return out, nil
}

func (g *gitlabRepo) Reactions(ctx context.Context, nodes []string) ([]importReactions, error) {
	out := make([]importReactions, len(nodes))
	for i, n := range nodes {
		k, err := gitlabKey(n)
		if err != nil {
			return nil, err
		}
		if k.Epic {
			continue
		}
		rs, others, err := g.r.Reactions(ctx, k)
		if err != nil && importer.Status(err) != http.StatusNotFound {
			return nil, err
		}
		out[i] = importReactions{rs, len(rs) + others}
	}
	return out, nil
}

func (g *gitlabRepo) Most() (pulls, timelines, reactions int) {
	return importOneByOne, importOneByOne, importOneByOne
}

func (g *gitlabRepo) Text(ctx context.Context, body string) (string, error) {
	var ts []gitlab.Target
	at := map[gitlab.Target]int{}
	for _, n := range gitlab.Names(body, g.at) {
		if _, ok := at[n.Target]; !ok {
			at[n.Target] = len(ts)
			ts = append(ts, n.Target)
		}
	}
	names, _, err := g.lookup(ctx, ts)
	if err != nil {
		return "", err
	}
	return gitlab.Rewrite(body, g.at, func(t gitlab.Target) string {
		if i, ok := at[t]; ok {
			return names[i]
		}
		return ""
	}), nil
}

func (g *gitlabRepo) URL(ctx context.Context, number int64) (string, error) {
	k, err := g.was(ctx, number)
	if err != nil {
		return "", err
	}
	return g.at.URL(gitlab.Target{Project: g.at.Project, Key: k}), nil
}
