package gitlab

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

func (a *Account) neutral() importer.Account {
	if a == nil {
		return importer.Account{}
	}
	return importer.Account{ID: a.ID, Login: a.Login, URL: a.URL}
}

// Reader reads one project's issues and merge requests. It remembers the
// labels, and the forks merge requests came from. It isn't for use by two
// at once.
type Reader struct {
	*Client
	Project int64 // its id

	labels map[string]string // name to ID
	forks  map[int64]string
}

func (r *Reader) path(k Key) string {
	kind := "/issues/"
	if k.Merge {
		kind = "/merge_requests/"
	}
	return project(r.Project) + kind + strconv.FormatInt(k.IID, 10)
}

// Labels lists the project's labels and its groups'. Of two with one name
// the project's own comes first, and is the one issues are given.
func (r *Reader) Labels(ctx context.Context) ([]importer.Label, error) {
	type label struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
		Own         bool   `json:"is_project_label"`
	}
	ls, err := all[label](ctx, r.Client, project(r.Project)+"/labels?include_ancestor_groups=true&per_page=100", 20000)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(ls, func(a, b label) int {
		switch {
		case a.Own && !b.Own:
			return -1
		case b.Own && !a.Own:
			return 1
		}
		return cmp.Compare(a.ID, b.ID)
	})
	names := map[string]string{}
	out := []importer.Label{}
	for _, l := range ls {
		if names[l.Name] != "" { // no issue could be told to have this one
			continue
		}
		x := importer.Label{ID: strconv.FormatInt(l.ID, 10), Name: l.Name, Color: strings.TrimPrefix(l.Color, "#"), Description: l.Description}
		names[l.Name] = x.ID
		out = append(out, x)
	}
	r.labels = names
	return out, nil
}

type milestone struct {
	ID          int64     `json:"id"`
	Title       string    `json:"title"`
	Description string    `json:"description"`
	State       string    `json:"state"` // active or closed
	Due         string    `json:"due_date"`
	Created     time.Time `json:"created_at"`
	Updated     time.Time `json:"updated_at"`
}

// Milestones lists the project's and its groups', closed ones too.
func (r *Reader) Milestones(ctx context.Context) ([]importer.Milestone, error) {
	ms, err := all[milestone](ctx, r.Client, project(r.Project)+"/milestones?include_ancestors=true&per_page=100", 20000)
	if err != nil {
		return nil, err
	}
	out := make([]importer.Milestone, len(ms))
	for i, m := range ms {
		out[i] = importer.Milestone{ID: strconv.FormatInt(m.ID, 10), Title: m.Title, Description: m.Description, Closed: m.State == "closed",
			Due: m.Due, Created: m.Created, Updated: m.Updated}
	}
	return out, nil
}

// item is an issue or a merge request, as a listing has it.
type item struct {
	ID           int64      `json:"id"`
	IID          int64      `json:"iid"`
	Title        string     `json:"title"`
	Description  string     `json:"description"`
	State        string     `json:"state"` // opened or closed; a merge request's also merged, or locked while it merges
	Author       *Account   `json:"author"`
	ClosedBy     *Account   `json:"closed_by"`
	Assignees    []Account  `json:"assignees"`
	Labels       []string   `json:"labels"`
	Milestone    *milestone `json:"milestone"`
	Confidential *bool      `json:"confidential"`
	Locked       bool       `json:"discussion_locked"`
	Notes        int        `json:"user_notes_count"`
	Created      time.Time  `json:"created_at"`
	Updated      time.Time  `json:"updated_at"`
	ClosedAt     *time.Time `json:"closed_at"`

	Draft     bool       `json:"draft"`
	MergedAt  *time.Time `json:"merged_at"`
	MergeUser *Account   `json:"merge_user"`
	MergedBy  *Account   `json:"merged_by"` // before 14.7
	Source    string     `json:"source_branch"`
	Target    string     `json:"target_branch"`
	SourceID  *int64     `json:"source_project_id"` // null once a fork is gone
	TargetID  int64      `json:"target_project_id"`
	Reviewers []Account  `json:"reviewers"`
	SHA       string     `json:"sha"`
	Merge     string     `json:"merge_commit_sha"`
	Squash    string     `json:"squash_commit_sha"`
	Diff      struct {
		Base string `json:"base_sha"`
		Head string `json:"head_sha"`
	} `json:"diff_refs"`
}

// itemID keeps the two kinds' ids apart, which GitLab counts separately.
func itemID(merge bool, id int64) string {
	if merge {
		return "mr" + strconv.FormatInt(id, 10)
	}
	return strconv.FormatInt(id, 10)
}

func (r *Reader) issue(ctx context.Context, i item, merge bool) (importer.Issue, error) {
	out := importer.Issue{ID: itemID(merge, i.ID), Number: i.IID, Pull: merge, Title: i.Title, Body: i.Description, Closed: i.State == "closed" || i.State == "merged",
		Author: i.Author.neutral(), Locked: i.Locked, Comments: i.Notes, Created: i.Created, Updated: i.Updated}
	if !merge {
		out.Confidential = i.Confidential == nil || *i.Confidential
	}
	if out.Closed {
		out.ClosedAt, out.ClosedBy = i.ClosedAt, i.ClosedBy.neutral()
		if i.State == "merged" {
			out.ClosedAt, out.ClosedBy = i.MergedAt, i.merger()
		}
	}
	if len(i.Labels) > 0 && r.labels == nil {
		if _, err := r.Labels(ctx); err != nil {
			return out, err
		}
	}
	for _, l := range i.Labels {
		if id := r.labels[l]; id != "" { // else it was made just now
			out.Labels = append(out.Labels, id)
		}
	}
	if i.Milestone != nil {
		out.Milestone = strconv.FormatInt(i.Milestone.ID, 10)
	}
	for _, a := range i.Assignees {
		out.Assignees = append(out.Assignees, a.neutral())
	}
	return out, nil
}

func (i item) merger() importer.Account {
	if i.MergeUser != nil {
		return i.MergeUser.neutral()
	}
	return i.MergedBy.neutral()
}

// IssuesPage reads a page of the issues or the merge requests, the oldest
// first, so that what is made meanwhile comes last. Confidential issues are
// missing from it for one below Planner.
func (r *Reader) IssuesPage(ctx context.Context, merge bool, next string) ([]importer.Issue, string, error) {
	first := project(r.Project) + "/issues?scope=all&state=all&order_by=created_at&sort=asc&pagination=keyset&per_page=100"
	if merge { // these have no keyset
		first = project(r.Project) + "/merge_requests?scope=all&state=all&order_by=created_at&sort=asc&per_page=100"
	}
	is, next, err := page[item](ctx, r.Client, first, next)
	if err != nil {
		return nil, "", err
	}
	out := make([]importer.Issue, len(is))
	for k, i := range is {
		if out[k], err = r.issue(ctx, i, merge); err != nil {
			return nil, "", err
		}
	}
	return out, next, nil
}

// Count is how many issues or merge requests there are. GitLab stops
// saying past 10,000, and then they are listed.
func (r *Reader) Count(ctx context.Context, merge bool) (int, error) {
	kind := "/issues"
	if merge {
		kind = "/merge_requests"
	}
	h, err := r.send(ctx, http.MethodGet, r.Host.web+"/api/v4"+project(r.Project)+kind+"?scope=all&state=all&per_page=1", nil, nil)
	if err != nil {
		return 0, err
	}
	if n, err := strconv.Atoi(h.Get("X-Total")); err == nil {
		return n, nil
	}
	n := 0
	for next := ""; ; {
		is, after, err := r.IssuesPage(ctx, merge, next)
		if n += len(is); err != nil || after == "" {
			return n, err
		}
		next = after
	}
}

// Issue reads one. One deleted since is an *importer.Error of status 404.
func (r *Reader) Issue(ctx context.Context, k Key) (importer.Issue, error) {
	var i item
	if _, err := r.get(ctx, r.path(k), &i); err != nil {
		return importer.Issue{}, err
	}
	return r.issue(ctx, i, k.Merge)
}

// --- conversations ---

// Talk is what was said on an issue or a merge request.
type Talk struct {
	Comments []importer.Comment // the oldest first
	Threads  []importer.Thread  // on lines of a merge request
	// Internal counts the internal notes that are left out: those on lines
	// of a merge request, which can't be confidential here. The others are
	// among Comments, as confidential ones.
	Internal int
}

type position struct {
	Head    string `json:"head_sha"`
	OldPath string `json:"old_path"`
	NewPath string `json:"new_path"`
	Type    string `json:"position_type"` // text, image or file
	Old     *int   `json:"old_line"`
	New     *int   `json:"new_line"`
	Range   *struct {
		Start struct {
			Old *int `json:"old_line"`
			New *int `json:"new_line"`
		} `json:"start"`
	} `json:"line_range"`
}

type note struct {
	ID           int64      `json:"id"`
	Body         string     `json:"body"`
	Author       *Account   `json:"author"`
	Created      time.Time  `json:"created_at"`
	Updated      time.Time  `json:"updated_at"`
	System       bool       `json:"system"`
	Internal     *bool      `json:"internal"`
	Confidential *bool      `json:"confidential"` // internal's name before 15.5
	Resolved     bool       `json:"resolved"`
	ResolvedBy   *Account   `json:"resolved_by"`
	ResolvedAt   *time.Time `json:"resolved_at"`
	Position     *position  `json:"position"`
}

// internal is true too when GitLab doesn't say.
func (n note) internal() bool {
	if n.Internal == nil && n.Confidential == nil {
		return true
	}
	return n.Internal != nil && *n.Internal || n.Confidential != nil && *n.Confidential
}

// thread is where a position is. A line that is on both sides goes by the
// new one, as here.
func (p position) thread() importer.Thread {
	t := importer.Thread{Path: p.NewPath, Commit: p.Head}
	if t.Path == "" {
		t.Path = p.OldPath
	}
	if p.Type != "" && p.Type != "text" {
		return t
	}
	line := p.New
	if line == nil {
		line, t.Left = p.Old, true
	}
	if line == nil {
		t.Left = false
		return t
	}
	t.Line = *line
	if p.Range != nil {
		start := p.Range.Start.New
		if t.Left {
			start = p.Range.Start.Old
		}
		if start != nil && *start > 0 && *start < t.Line {
			t.Start = *start
		}
	}
	return t
}

// Talk reads it: at least a request for each. What GitLab itself noted
// ("changed the description") is left out; Events has what matters of it.
func (r *Reader) Talk(ctx context.Context, k Key) (Talk, error) {
	type discussion struct {
		Notes []note `json:"notes"`
	}
	var t Talk
	ds, err := all[discussion](ctx, r.Client, r.path(k)+"/discussions?per_page=100", 100000)
	if err != nil {
		return t, err
	}
	seen := map[int64]bool{} // a page may slip by one as another is made
	for _, d := range ds {
		var on *importer.Thread
		hidden := false
		for _, n := range d.Notes {
			if n.System || seen[n.ID] {
				continue
			}
			seen[n.ID] = true
			// An answer to an internal note is one too.
			hidden = hidden || n.internal()
			id := strconv.FormatInt(n.ID, 10)
			if on == nil && n.Position != nil && !hidden {
				x := n.Position.thread()
				on = &x
			}
			if on == nil {
				t.Comments = append(t.Comments, importer.Comment{ID: id, Body: n.Body, By: n.Author.neutral(), Created: n.Created, Updated: n.Updated,
					Confidential: hidden})
				continue
			}
			if hidden { // in a thread on lines, which can't be confidential here
				t.Internal++
				continue
			}
			on.Comments = append(on.Comments, importer.LineComment{ID: id, Body: n.Body, By: n.Author.neutral(), At: n.Created, Updated: n.Updated})
			if len(on.Comments) == 1 { // GitLab resolves all of a thread at once
				on.Resolved, on.ResolvedAt, on.ResolvedBy = n.Resolved, n.ResolvedAt, n.ResolvedBy.neutral()
			}
		}
		if on != nil {
			t.Threads = append(t.Threads, *on)
		}
	}
	slices.SortStableFunc(t.Comments, func(a, b importer.Comment) int { return a.Created.Compare(b.Created) })
	return t, nil
}

// --- merge requests ---

// Pull reads what a merge request has that an issue hasn't, with its
// approvals as reviews. Its Threads come from Talk.
func (r *Reader) Pull(ctx context.Context, iid int64) (importer.Pull, error) {
	k := Key{Merge: true, IID: iid}
	var i item
	if _, err := r.get(ctx, r.path(k), &i); err != nil {
		return importer.Pull{}, err
	}
	p := importer.Pull{Draft: i.Draft, HeadRef: i.Source, HeadSHA: i.SHA, BaseRef: i.Target, BaseSHA: i.Diff.Base}
	if p.HeadSHA == "" {
		p.HeadSHA = i.Diff.Head
	}
	if i.State == "merged" {
		p.MergedAt, p.MergedBy = i.MergedAt, i.merger()
		if p.MergedAt == nil { // some old ones have none
			p.MergedAt = &i.Updated
		}
		// A fast-forward has no merge commit, and maybe a squashed one.
		p.MergeCommit = cmp.Or(i.Merge, i.Squash, p.HeadSHA)
	}
	if i.SourceID == nil || *i.SourceID != i.TargetID {
		p.Cross = true
		if i.SourceID != nil {
			name, err := r.fork(ctx, *i.SourceID)
			if err != nil {
				return p, err
			}
			p.HeadRepo = name
		}
	}
	for _, a := range i.Reviewers {
		p.Reviewers = append(p.Reviewers, a.neutral())
	}
	var a struct {
		By []struct {
			User *Account   `json:"user"`
			At   *time.Time `json:"approved_at"`
		} `json:"approved_by"`
	}
	if _, err := r.get(ctx, r.path(k)+"/approvals", &a); err != nil {
		return p, err
	}
	for _, x := range a.By {
		by := x.User.neutral()
		if by.ID == 0 {
			continue
		}
		at := i.Updated
		if x.At != nil {
			at = *x.At
		}
		// It has no id, and a person has one for a merge request at most.
		p.Reviews = append(p.Reviews, importer.Review{ID: "approval" + strconv.FormatInt(i.ID, 10) + "-" + strconv.FormatInt(by.ID, 10),
			State: "APPROVED", Commit: p.HeadSHA, By: by, At: at, Updated: at})
	}
	return p, nil
}

// fork is a project's full path, "" if it is gone or hidden.
func (r *Reader) fork(ctx context.Context, id int64) (string, error) {
	if n, ok := r.forks[id]; ok {
		return n, nil
	}
	var p Project
	_, err := r.get(ctx, project(id), &p)
	if s := importer.Status(err); s == http.StatusNotFound || s == http.StatusForbidden {
		p, err = Project{}, nil
	}
	if err != nil {
		return "", err
	}
	if r.forks == nil {
		r.forks = map[int64]string{}
	}
	r.forks[id] = p.FullPath
	return p.FullPath, nil
}

// --- timelines, and reactions ---

// Events reads when one was closed and opened, and its labels and
// milestones, the oldest first: three requests. A merge isn't among them,
// as Pull has it.
func (r *Reader) Events(ctx context.Context, k Key) ([]importer.Event, error) {
	type event struct {
		User   *Account  `json:"user"`
		At     time.Time `json:"created_at"`
		State  string    `json:"state"`
		Commit string    `json:"source_commit"`
		Merge  *int64    `json:"source_merge_request_id"` // its id, not its number
		Action string    `json:"action"`
		Label  *struct {
			Name  string `json:"name"`
			Color string `json:"color"`
		} `json:"label"` // null once it is deleted
		Milestone *struct {
			Title string `json:"title"`
		} `json:"milestone"`
	}
	out := []importer.Event{}
	for _, kind := range []string{"state", "label", "milestone"} {
		es, err := all[event](ctx, r.Client, r.path(k)+"/resource_"+kind+"_events?per_page=100", 100000)
		if err != nil {
			return nil, err
		}
		for _, e := range es {
			x := importer.Event{At: e.At, By: e.User.neutral()}
			switch kind {
			case "state":
				switch e.State {
				case "closed":
					x.Kind, x.CloserCommit = "closed", e.Commit
					if e.Merge != nil {
						x.CloserPull = itemID(true, *e.Merge)
					}
				case "opened", "reopened":
					x.Kind = "reopened"
				}
			case "label":
				if e.Label == nil {
					continue
				}
				x.Label, x.Color = e.Label.Name, strings.TrimPrefix(e.Label.Color, "#")
				x.Kind = map[string]string{"add": "labeled", "remove": "unlabeled"}[e.Action]
			case "milestone":
				if e.Milestone == nil {
					continue
				}
				x.Milestone = e.Milestone.Title
				x.Kind = map[string]string{"add": "milestoned", "remove": "demilestoned"}[e.Action]
			}
			if x.Kind != "" {
				out = append(out, x)
			}
		}
	}
	slices.SortStableFunc(out, func(a, b importer.Event) int { return a.At.Compare(b.At) })
	return out, nil
}

var reactionNames = map[string]string{"thumbsup": "+1", "thumbsdown": "-1", "laughing": "laugh", "tada": "hooray",
	"confused": "confused", "heart": "heart", "rocket": "rocket", "eyes": "eyes"}

// Reactions reads those on an issue or a merge request itself, and counts
// the ones Hagane hasn't. Those on comments would take a request for each
// comment, so they aren't read.
func (r *Reader) Reactions(ctx context.Context, k Key) (out []importer.Reaction, others int, err error) {
	type award struct {
		Name string    `json:"name"`
		User *Account  `json:"user"`
		At   time.Time `json:"created_at"`
	}
	as, err := all[award](ctx, r.Client, r.path(k)+"/award_emoji?per_page=100", 100000)
	for _, a := range as {
		if n := reactionNames[a.Name]; n != "" {
			out = append(out, importer.Reaction{Content: n, By: a.User.neutral(), At: a.At})
		} else {
			others++
		}
	}
	return out, others, err
}
