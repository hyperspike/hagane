package gitea

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/importer"
)

// Issues, pull requests, comments and what happened to them. A comment's
// node is "c" and its id; an issue's, "i" and its number, by which Gitea
// asks for its reactions and timeline. Gitea doesn't say how many
// reactions anything has, so each says it has some, to be asked.

func list(full, rest string) string {
	sep := "?"
	if strings.Contains(rest, "?") {
		sep = "&"
	}
	return "/repos/" + repoPath(full) + "/" + rest + sep + "limit=" + strconv.Itoa(Limit) + "&page=1"
}

type label struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Description string `json:"description"`
	Exclusive   bool   `json:"exclusive"`
}

// Labels are the repo's, and those of its org that its issues have.
func (c *Client) Labels(ctx context.Context, full string) ([]importer.Label, error) {
	ls, err := all[label](ctx, c, list(full, "labels"), 20000)
	out := make([]importer.Label, len(ls))
	for i, l := range ls {
		out[i] = importer.Label{ID: strconv.FormatInt(l.ID, 10), Name: l.Name, Color: strings.TrimPrefix(strings.ToLower(l.Color), "#"),
			Description: l.Description, Exclusive: l.Exclusive}
	}
	return out, err
}

type milestone struct {
	ID          int64      `json:"id"`
	Title       string     `json:"title"`
	Description string     `json:"description"`
	State       string     `json:"state"`
	Due         *time.Time `json:"due_on"`
	Closed      *time.Time `json:"closed_at"`
	Created     time.Time  `json:"created_at"`
	Updated     *time.Time `json:"updated_at"`
}

func (c *Client) Milestones(ctx context.Context, full string) ([]importer.Milestone, error) {
	ms, err := all[milestone](ctx, c, list(full, "milestones?state=all"), 20000)
	out := make([]importer.Milestone, len(ms))
	for i, m := range ms {
		x := importer.Milestone{ID: strconv.FormatInt(m.ID, 10), Title: m.Title, Description: m.Description, Closed: m.State == "closed",
			Created: m.Created, Updated: m.Created}
		if m.Updated != nil {
			x.Updated = *m.Updated
		}
		if m.Due != nil {
			x.Due = m.Due.UTC().Format(time.DateOnly)
		}
		if x.Closed {
			x.ClosedAt = m.Closed
		}
		out[i] = x
	}
	return out, err
}

type issue struct {
	ID        int64    `json:"id"`
	Number    int64    `json:"number"`
	Title     string   `json:"title"`
	Body      string   `json:"body"`
	User      *Account `json:"user"`
	Labels    []label  `json:"labels"`
	Milestone *struct {
		ID int64 `json:"id"`
	} `json:"milestone"`
	Assignees []*Account `json:"assignees"`
	State     string     `json:"state"`
	Locked    bool       `json:"is_locked"`
	Comments  int        `json:"comments"`
	Created   time.Time  `json:"created_at"`
	Updated   time.Time  `json:"updated_at"`
	Closed    *time.Time `json:"closed_at"`
	Pull      *struct {
		Merged bool `json:"merged"`
	} `json:"pull_request"`
}

func (i issue) neutral() importer.Issue {
	x := importer.Issue{ID: strconv.FormatInt(i.ID, 10), Node: "i" + strconv.FormatInt(i.Number, 10), Number: i.Number, Pull: i.Pull != nil,
		Title: i.Title, Body: i.Body, Closed: i.State == "closed", Author: i.User.neutral(), Labels: []string{}, Assignees: []importer.Account{},
		Locked: i.Locked, Comments: i.Comments, Reactions: 1, Created: i.Created, Updated: i.Updated}
	if x.Closed {
		x.ClosedAt, x.Reason = i.Closed, "completed"
	}
	for _, l := range i.Labels {
		x.Labels = append(x.Labels, strconv.FormatInt(l.ID, 10))
	}
	if !x.Pull {
		// Gitea doesn't list how many block it, so each is asked.
		x.Plan = &importer.IssuePlan{BlockedBy: 1}
	}
	if i.Milestone != nil {
		x.Milestone = strconv.FormatInt(i.Milestone.ID, 10)
	}
	for _, a := range i.Assignees {
		if n := a.neutral(); n.ID != 0 {
			x.Assignees = append(x.Assignees, n)
		}
	}
	return x
}

// IssuesPage reads a page of a repo's issues and pull requests together.
// Gitea lists the newest first, and has no other order: what is made
// meanwhile pushes those after it on, so that some come twice and none is
// missed.
func (c *Client) IssuesPage(ctx context.Context, full, next string) ([]importer.Issue, string, error) {
	is, next, err := page[issue](ctx, c, list(full, "issues?state=all"), next)
	out := make([]importer.Issue, len(is))
	for k, i := range is {
		out[k] = i.neutral()
	}
	return out, next, err
}

// Issue reads one, an issue or a pull request.
func (c *Client) Issue(ctx context.Context, full string, number int64) (importer.Issue, error) {
	var i issue
	_, _, err := c.get(ctx, "/repos/"+repoPath(full)+"/issues/"+strconv.FormatInt(number, 10), &i)
	return i.neutral(), err
}

// Count is how many issues, or pull requests, a repo has.
func (c *Client) Count(ctx context.Context, full string, pulls bool) (int, error) {
	kind := "issues"
	if pulls {
		kind = "pulls"
	}
	var is []issue
	_, n, err := c.get(ctx, "/repos/"+repoPath(full)+"/issues?state=all&type="+kind+"&limit=1&page=1", &is)
	if err == nil && n < 0 {
		err = fmt.Errorf("%s doesn't say how many %s there are", c.forge(), kind)
	}
	return n, err
}

// Last is the highest number given: the newest issue's or pull request's.
func (c *Client) Last(ctx context.Context, full string) (int64, error) {
	var is []issue
	_, _, err := c.get(ctx, "/repos/"+repoPath(full)+"/issues?state=all&limit=1&page=1", &is)
	if err != nil || len(is) == 0 {
		return 0, err
	}
	return is[0].Number, nil
}

type comment struct {
	ID      int64     `json:"id"`
	Body    string    `json:"body"`
	User    *Account  `json:"user"`
	Issue   string    `json:"issue_url"`
	Pull    string    `json:"pull_request_url"`
	Created time.Time `json:"created_at"`
	Updated time.Time `json:"updated_at"`
}

// number is of what it is on, from the address of that.
func (c comment) number() int64 {
	for _, u := range []string{c.Issue, c.Pull} {
		if u == "" {
			continue
		}
		if p, err := url.Parse(u); err == nil {
			if n, err := strconv.ParseInt(path.Base(p.Path), 10, 64); err == nil {
				return n
			}
		}
	}
	return 0
}

func (c comment) neutral() importer.Comment {
	id := strconv.FormatInt(c.ID, 10)
	return importer.Comment{ID: id, Node: "c" + id, Body: c.Body, Number: c.number(), By: c.User.neutral(), Created: c.Created, Updated: c.Updated, Reactions: 1}
}

// CommentsPage reads a page of the comments on all of a repo's issues and
// pull requests, the oldest first. Those on a pull request's lines are
// its reviews'.
func (c *Client) CommentsPage(ctx context.Context, full, next string) ([]importer.Comment, string, error) {
	cs, next, err := page[comment](ctx, c, list(full, "issues/comments"), next)
	out := make([]importer.Comment, len(cs))
	for i, x := range cs {
		out[i] = x.neutral()
	}
	return out, next, err
}

// IssueComments are one issue's.
func (c *Client) IssueComments(ctx context.Context, full string, number int64) ([]importer.Comment, error) {
	cs, err := all[comment](ctx, c, list(full, "issues/"+strconv.FormatInt(number, 10)+"/comments"), 100000)
	out := make([]importer.Comment, len(cs))
	for i, x := range cs {
		out[i] = x.neutral()
		out[i].Number = number
	}
	return out, err
}

// --- pull requests ---

type branch struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		FullName string `json:"full_name"`
	} `json:"repo"`
	RepoID int64 `json:"repo_id"`
}

type pull struct {
	Number      int64      `json:"number"`
	Title       string     `json:"title"`
	Draft       bool       `json:"draft"`
	Merged      bool       `json:"merged"`
	MergedAt    *time.Time `json:"merged_at"`
	MergedBy    *Account   `json:"merged_by"`
	MergeCommit *string    `json:"merge_commit_sha"`
	Head        branch     `json:"head"`
	Base        branch     `json:"base"`
	Reviewers   []*Account `json:"requested_reviewers"`
}

// wip are the starts of a title by which Gitea's default settings make a
// pull request a draft, where its API has no draft of its own.
var wip = []string{"WIP:", "[WIP]"}

type review struct {
	ID        int64     `json:"id"`
	User      *Account  `json:"user"`
	State     string    `json:"state"` // APPROVED, REQUEST_CHANGES, COMMENT, PENDING, REQUEST_REVIEW
	Body      string    `json:"body"`
	Commit    string    `json:"commit_id"`
	Dismissed bool      `json:"dismissed"`
	Submitted time.Time `json:"submitted_at"`
	Updated   time.Time `json:"updated_at"`
	Comments  int       `json:"comments_count"`
}

type lineComment struct {
	ID       int64     `json:"id"`
	Body     string    `json:"body"`
	User     *Account  `json:"user"`
	Resolver *Account  `json:"resolver"`
	Review   int64     `json:"pull_request_review_id"`
	Path     string    `json:"path"`
	Commit   string    `json:"commit_id"`
	Original string    `json:"original_commit_id"`
	Hunk     string    `json:"diff_hunk"`
	Line     int       `json:"position"`          // on the side after
	Old      int       `json:"original_position"` // on the side before
	Created  time.Time `json:"created_at"`
	Updated  time.Time `json:"updated_at"`
}

var reviewStates = map[string]string{"APPROVED": "APPROVED", "REQUEST_CHANGES": "CHANGES_REQUESTED", "COMMENT": "COMMENTED"}

// Pull reads what a pull request has that an issue hasn't: its branches,
// its reviews, and their threads on its lines. A comment's thread is the
// line it is on, of the commit it was made at.
func (c *Client) Pull(ctx context.Context, full string, number int64) (importer.Pull, error) {
	n := strconv.FormatInt(number, 10)
	var p pull
	if _, _, err := c.get(ctx, "/repos/"+repoPath(full)+"/pulls/"+n, &p); err != nil {
		return importer.Pull{}, err
	}
	out := importer.Pull{Draft: p.Draft, MergedAt: p.MergedAt, HeadRef: p.Head.Ref, HeadSHA: p.Head.SHA, BaseRef: p.Base.Ref, BaseSHA: p.Base.SHA,
		Reviewers: []importer.Account{}, Reviews: []importer.Review{}, Threads: []importer.Thread{}}
	for _, w := range wip {
		out.Draft = out.Draft || strings.HasPrefix(strings.ToUpper(p.Title), w)
	}
	if p.Merged {
		out.MergedBy = p.MergedBy.neutral()
		if p.MergeCommit != nil {
			out.MergeCommit = *p.MergeCommit
		}
	} else {
		out.MergedAt = nil
	}
	base := ""
	if p.Base.Repo != nil {
		base = p.Base.Repo.FullName
	}
	if p.Head.Repo != nil && !strings.EqualFold(p.Head.Repo.FullName, base) {
		out.Cross, out.HeadRepo = true, p.Head.Repo.FullName
	} else if p.Head.Repo == nil && p.Head.RepoID != p.Base.RepoID {
		out.Cross = true // its fork is gone
	}
	for _, r := range p.Reviewers {
		if a := r.neutral(); a.ID != 0 {
			out.Reviewers = append(out.Reviewers, a)
		}
	}
	rs, err := all[review](ctx, c, list(full, "pulls/"+n+"/reviews"), 10000)
	if err != nil {
		return out, err
	}
	type at struct {
		path, commit string
		line         int
		left         bool
	}
	threads := map[at]*importer.Thread{}
	var order []at
	for _, r := range rs {
		if r.State == "PENDING" || r.State == "REQUEST_REVIEW" {
			continue // not submitted, or no review at all
		}
		id := strconv.FormatInt(r.ID, 10)
		if state, ok := reviewStates[r.State]; ok && (r.Body != "" || state != "COMMENTED" || r.Comments == 0) {
			x := importer.Review{ID: id, State: state, Body: r.Body, Commit: r.Commit, By: r.User.neutral(), At: r.Submitted, Updated: r.Updated}
			if r.Dismissed {
				x.Dismissed = &importer.Dismissal{At: r.Updated}
			}
			out.Reviews = append(out.Reviews, x)
		}
		if r.Comments == 0 {
			continue
		}
		var lcs []lineComment
		if _, _, err := c.get(ctx, "/repos/"+repoPath(full)+"/pulls/"+n+"/reviews/"+id+"/comments", &lcs); err != nil {
			return out, err
		}
		for _, l := range lcs {
			k := at{path: l.Path, commit: l.Original, line: l.Line}
			if k.commit == "" {
				k.commit = l.Commit
			}
			if l.Line == 0 {
				k.line, k.left = l.Old, l.Old != 0
			}
			t, ok := threads[k]
			if !ok {
				t = &importer.Thread{Path: k.path, Commit: k.commit, Hunk: l.Hunk, Line: k.line, Left: k.left}
				threads[k] = t
				order = append(order, k)
			}
			if l.Resolver != nil {
				t.Resolved, t.ResolvedBy = true, l.Resolver.neutral()
			}
			t.Comments = append(t.Comments, importer.LineComment{ID: strconv.FormatInt(l.ID, 10), Body: l.Body, Review: id, By: l.User.neutral(),
				At: l.Created, Updated: l.Updated})
		}
	}
	for _, k := range order {
		t := threads[k]
		sort.SliceStable(t.Comments, func(a, b int) bool { return t.Comments[a].At.Before(t.Comments[b].At) })
		out.Threads = append(out.Threads, *t)
	}
	return out, nil
}

// --- timelines and reactions ---

type event struct {
	Type      string    `json:"type"`
	User      *Account  `json:"user"`
	At        time.Time `json:"created_at"`
	Body      string    `json:"body"`
	Label     *label    `json:"label"`
	Milestone *struct {
		Title string `json:"title"`
	} `json:"milestone"`
	OldMilestone *struct {
		Title string `json:"title"`
	} `json:"old_milestone"`
	Assignee *Account `json:"assignee"`
	Removed  bool     `json:"removed_assignee"`
	OldTitle string   `json:"old_title"`
	NewTitle string   `json:"new_title"`
	OldRef   string   `json:"old_ref"`
	NewRef   string   `json:"new_ref"`
	Commit   string   `json:"ref_commit_sha"`
	Review   int64    `json:"review_id"`
}

func (e event) neutral() (importer.Event, bool) {
	x := importer.Event{At: e.At, By: e.User.neutral()}
	switch e.Type {
	case "close":
		x.Kind, x.CloserCommit = "closed", e.Commit
	case "reopen":
		x.Kind = "reopened"
	case "label":
		if e.Label == nil {
			return x, false
		}
		x.Kind, x.Label, x.Color = "labeled", e.Label.Name, strings.TrimPrefix(e.Label.Color, "#")
		if e.Body != "1" {
			x.Kind = "unlabeled"
		}
	case "milestone":
		switch {
		case e.Milestone != nil:
			x.Kind, x.Milestone = "milestoned", e.Milestone.Title
		case e.OldMilestone != nil:
			x.Kind, x.Milestone = "demilestoned", e.OldMilestone.Title
		default:
			return x, false
		}
	case "assignees", "review_request":
		x.Kind, x.Whom = "assigned", e.Assignee.neutral()
		switch {
		case e.Type == "assignees" && e.Removed:
			x.Kind = "unassigned"
		case e.Type == "review_request" && e.Removed:
			x.Kind = "review_request_removed"
		case e.Type == "review_request":
			x.Kind = "review_requested"
		}
	case "change_title":
		x.Kind, x.From, x.To = "renamed", e.OldTitle, e.NewTitle
	case "lock":
		x.Kind, x.Reason = "locked", e.Body
	case "unlock":
		x.Kind = "unlocked"
	case "change_target_branch":
		x.Kind, x.From, x.To = "base_changed", e.OldRef, e.NewRef
	case "dismiss_review":
		x.Kind, x.Message = "review_dismissed", e.Body
		if e.Review != 0 {
			x.Review = strconv.FormatInt(e.Review, 10)
		}
	default:
		return x, false
	}
	return x, true
}

// Events are what happened to an issue or pull request, by its number,
// without its comments and reviews.
func (c *Client) Events(ctx context.Context, full string, number int64) ([]importer.Event, error) {
	es, err := all[event](ctx, c, list(full, "issues/"+strconv.FormatInt(number, 10)+"/timeline"), 100000)
	var out []importer.Event
	for _, e := range es {
		if x, ok := e.neutral(); ok {
			out = append(out, x)
		}
	}
	return out, err
}

// reactionNames are Gitea's that Hagane has.
var reactionNames = []string{"+1", "-1", "laugh", "hooray", "confused", "heart", "rocket", "eyes"}

// Reactions are those on what node names, and how many others it has
// that Hagane has no name for.
func (c *Client) Reactions(ctx context.Context, full, node string) ([]importer.Reaction, int, error) {
	if len(node) < 2 {
		return nil, 0, fmt.Errorf("%q names nothing on %s", node, c.forge())
	}
	where := "issues/" + node[1:] + "/reactions"
	if node[0] == 'c' {
		where = "issues/comments/" + node[1:] + "/reactions"
	}
	var rs []struct {
		User    *Account  `json:"user"`
		Content string    `json:"content"`
		At      time.Time `json:"created_at"`
	}
	// A comment's are never paged.
	if _, _, err := c.get(ctx, "/repos/"+repoPath(full)+"/"+where, &rs); err != nil {
		return nil, 0, err
	}
	var out []importer.Reaction
	others := 0
	for _, r := range rs {
		if !slices.Contains(reactionNames, r.Content) {
			others++
			continue
		}
		out = append(out, importer.Reaction{Content: r.Content, By: r.User.neutral(), At: r.At})
	}
	return out, others, nil
}

// --- planning ---

type depIssue struct {
	Number int64 `json:"number"`
	Repo   struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
	Pull *struct{} `json:"pull_request"`
}

// Relations are what blocks the issue: Gitea's dependencies. What it
// blocks is said by those, and it has no sub-issues.
func (c *Client) Relations(ctx context.Context, full string, number int64) (importer.Relations, error) {
	out := importer.Relations{Number: number, BlockedBy: []importer.IssueRef{}}
	ds, err := all[depIssue](ctx, c, list(full, "issues/"+strconv.FormatInt(number, 10)+"/dependencies"), 10000)
	if err != nil { // 404 too where they are turned off: what came before stays
		return out, err
	}
	for _, d := range ds {
		r := importer.IssueRef{Number: d.Number, Pull: d.Pull != nil}
		if !strings.EqualFold(d.Repo.FullName, full) {
			r.Repo = d.Repo.FullName
		}
		out.BlockedBy = append(out.BlockedBy, r)
	}
	return out, nil
}
