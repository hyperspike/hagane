package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer/github"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Pull requests, and timelines (docs/design/importers.md §9). The issues'
// listing has brought a pull request's conversation by now; this adds its
// branches, reviews and line comments. Its commits came with the history,
// at refs/pull/N/head.

const importHunk = 20000 // characters of a diff kept around a line comment

// The rows 00118's functions take.
type (
	importPull struct {
		Key         string         `json:"key"`
		HeadRef     string         `json:"head_ref"`
		BaseRef     string         `json:"base_ref"`
		HeadSHA     string         `json:"head_sha"`
		BaseSHA     string         `json:"base_sha"`
		Draft       bool           `json:"draft"`
		MergedAt    *time.Time     `json:"merged_at"`
		MergedBy    *importWho     `json:"merged_by"`
		MergeCommit *string        `json:"merge_commit"`
		Cross       bool           `json:"cross"`
		HeadRepo    string         `json:"head_repo"`
		Reviewers   []*importWho   `json:"reviewers"`
		Reviews     []importReview `json:"reviews"`
		Lines       []importLine   `json:"lines"`
		ReviewCount int            `json:"review_count"`
		LineCount   int            `json:"line_count"`
	}
	importReview struct {
		ID             string     `json:"id"`
		State          string     `json:"state"`
		Body           string     `json:"body"`
		Author         *importWho `json:"author"`
		Commit         string     `json:"commit"`
		At             time.Time  `json:"at"`
		UpdatedAt      time.Time  `json:"updated_at"`
		DismissedAt    *time.Time `json:"dismissed_at"`
		DismissedBy    *importWho `json:"dismissed_by"`
		DismissMessage string     `json:"dismiss_message"`
		Reactions      int        `json:"reactions"`
	}
	importLine struct {
		ID         string     `json:"id"`
		Review     string     `json:"review"`
		Root       string     `json:"root"`
		Author     *importWho `json:"author"`
		Path       string     `json:"path"`
		Line       int        `json:"line"`
		StartLine  *int       `json:"start_line"`
		Side       string     `json:"side"`
		Commit     string     `json:"commit"`
		Body       string     `json:"body"`
		Hunk       string     `json:"hunk"`
		CreatedAt  time.Time  `json:"created_at"`
		UpdatedAt  time.Time  `json:"updated_at"`
		ResolvedAt *time.Time `json:"resolved_at"`
		ResolvedBy *importWho `json:"resolved_by"`
		Reactions  int        `json:"reactions"`
	}
	importEvent struct {
		Kind   string         `json:"kind"`
		At     time.Time      `json:"at"`
		By     *importWho     `json:"by"`
		Data   map[string]any `json:"data"`
		Review string         `json:"review"`
	}
	importTimeline struct {
		Key    string        `json:"key"`
		Events []importEvent `json:"events"`
	}
)

var importVerdicts = map[string]string{"APPROVED": "approved", "CHANGES_REQUESTED": "changes_requested"}

// hunk keeps the end of a diff, which is where the comment is.
func hunk(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	if utf8.RuneCountInString(s) <= importHunk {
		return s
	}
	r := []rune(s)
	_, s, _ = strings.Cut(string(r[len(r)-importHunk:]), "\n")
	return s
}

func (m *issueJob) pullRow(key string, number int64, p *github.Pull) importPull {
	r := importPull{Key: key, HeadRef: cut(p.HeadRef, 255), BaseRef: cut(p.BaseRef, 255), HeadSHA: p.HeadSHA, BaseSHA: p.BaseSHA, Draft: p.Draft,
		MergedAt: p.MergedAt, MergedBy: importWhoOf(p.MergedBy), Cross: p.Cross || p.HeadRef == p.BaseRef, HeadRepo: p.HeadRepo,
		Reviewers: []*importWho{}, Reviews: []importReview{}, Lines: []importLine{}, ReviewCount: len(p.Reviews)}
	if p.MergedAt != nil {
		c := p.MergeCommit
		if c == "" { // some old ones have none
			c = p.HeadSHA
		}
		r.MergeCommit = &c
	}
	if !r.Cross {
		r.HeadRepo = ""
	}
	for _, a := range p.Reviewers {
		if w := importWhoOf(a); w != nil {
			r.Reviewers = append(r.Reviewers, w)
		}
	}
	for _, v := range p.Reviews {
		x := importReview{ID: v.ID, State: "commented", Body: m.text(v.Body, number), Author: importWhoOf(v.By), Commit: v.Commit, At: v.At, UpdatedAt: v.Updated, Reactions: v.Reactions}
		if s, ok := importVerdicts[v.State]; ok {
			x.State = s
		}
		if d := v.Dismissed; d != nil {
			x.DismissedAt, x.DismissedBy, x.DismissMessage = &d.At, importWhoOf(d.By), cut(strings.ReplaceAll(d.Message, "\x00", ""), 1000)
		}
		r.Reviews = append(r.Reviews, x)
	}
	for _, t := range p.Threads {
		side := "right"
		if t.Left {
			side = "left"
		}
		for i, c := range t.Comments {
			body := m.text(c.Body, number)
			if strings.TrimSpace(body) == "" {
				body = "*No text.*"
			}
			x := importLine{ID: c.ID, Review: c.Review, Author: importWhoOf(c.By), Path: t.Path, Line: t.Line, Side: side, Commit: t.Commit,
				CreatedAt: c.At, UpdatedAt: c.Updated, Reactions: c.Reactions}
			if t.Start > 0 {
				x.StartLine = &t.Start
			}
			if i == 0 {
				x.Hunk = hunk(t.Hunk)
				if t.Resolved { // GitHub doesn't say when
					x.ResolvedAt, x.ResolvedBy = &t.Comments[len(t.Comments)-1].Updated, importWhoOf(t.ResolvedBy)
				}
			} else {
				x.Root = t.Comments[0].ID
			}
			if t.Line < 1 { // about the file as a whole, which there is no place for here
				x.Line, x.StartLine = 1, nil
				if i == 0 {
					body = "*On the whole file:*\n\n" + body
				}
			}
			x.Body = github.Fit(body, m.url(number))
			r.Lines = append(r.Lines, x)
		}
	}
	r.LineCount = len(r.Lines)
	return r
}

// walk goes over the issues and pull requests that are here, or the pull
// requests alone, from where the phase's cursor is.
func (m *issueJob) walk(ctx context.Context, pulls bool, lim int, each func(rows []db.ImportNodesRow, nodes []string, cursor string) error) error {
	p, err := m.progress(ctx)
	if err != nil {
		return err
	}
	after, _ := strconv.ParseInt(p.Cursor, 10, 64)
	for {
		rows, err := m.q.ImportNodes(ctx, db.ImportNodesParams{ID: m.c.ID, Lease: m.c.Lease, OnlyPulls: pulls, After: after, Lim: int32(lim)})
		if err != nil || len(rows) == 0 {
			return err
		}
		nodes := make([]string, len(rows))
		for i, r := range rows {
			nodes[i] = r.Node
		}
		after = rows[len(rows)-1].Number
		if err := each(rows, nodes, strconv.FormatInt(after, 10)); err != nil {
			return err
		}
	}
}

func (m *issueJob) pulls(ctx context.Context) error {
	err := m.walk(ctx, true, github.MaxPulls, func(rows []db.ImportNodesRow, nodes []string, cursor string) error {
		ps, err := m.src.Pulls(ctx, nodes)
		if err != nil {
			return err
		}
		out := []importPull{}
		for i, r := range rows {
			if ps[i] == nil {
				if err := m.gone(ctx, r.Key, r.Number); err != nil {
					return err
				}
				continue
			}
			out = append(out, m.pullRow(r.Key, r.Number, ps[i]))
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		return held(m.q.ImportPulls(ctx, db.ImportPullsParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b, Cursor: cursor, Now: m.s.now()}))
	})
	if err != nil {
		return err
	}
	heads, err := m.heads(ctx)
	if err != nil {
		return err
	}
	p, err := m.progress(ctx)
	if err != nil {
		return err
	}
	return m.phase(ctx, "events", 0, "", api.ImportReport{PullHeads: heads, Reviews: &api.ImportCount{Source: int(p.ReviewsSource), Arrived: int(p.Reviews)},
		LineComments: &api.ImportCount{Source: int(p.LinesSource), Arrived: int(p.Lines)}})
}

// gone removes a pull request that GitHub deleted since it was listed.
func (m *issueJob) gone(ctx context.Context, key string, number int64) error {
	_, err := m.src.Issue(ctx, m.owner, m.name, number)
	switch github.Status(err) {
	case http.StatusMovedPermanently, http.StatusNotFound, http.StatusGone:
	default:
		if err == nil {
			err = fmt.Errorf("GitHub has pull request %d, and gave nothing for it", number)
		}
		return err
	}
	if _, err := m.src.Repo(ctx, m.owner, m.name); err != nil {
		return err // it is the whole repo that can't be read
	}
	return held(m.q.ImportGone(ctx, db.ImportGoneParams{ID: m.c.ID, Lease: m.c.Lease, SourceID: key, Now: m.s.now()}))
}

// heads looks for the commits of every open pull request: without them it
// can't be reviewed or merged. One opened since the fetch has none yet.
func (m *issueJob) heads(ctx context.Context) (*api.ImportRefCount, error) {
	open, err := m.q.ImportOpenPulls(ctx, db.ImportOpenPullsParams{ID: m.c.ID, Lease: m.c.Lease})
	if err != nil {
		return nil, err
	}
	key := RepoKey{ID: m.c.RepoID.String(), GitdbID: m.c.GitdbID}
	n := &api.ImportRefCount{Source: len(open), Missing: []string{}}
	for _, x := range open {
		_, ok, err := m.s.git.Ref(ctx, key, pullRef(x))
		if err != nil {
			return nil, err
		}
		if ok {
			n.Arrived++
		} else if len(n.Missing) < 20 {
			n.Missing = append(n.Missing, strconv.FormatInt(x, 10))
		}
	}
	return n, nil
}

// --- timelines ---

func (m *issueJob) events(ctx context.Context) error {
	err := m.walk(ctx, false, github.MaxTimelines, func(rows []db.ImportNodesRow, nodes []string, cursor string) error {
		ts, err := m.src.Timelines(ctx, nodes)
		if err != nil {
			return err
		}
		out := make([]importTimeline, len(rows))
		for i, r := range rows {
			out[i] = importTimeline{Key: r.Key, Events: []importEvent{}}
			for _, e := range ts[i] {
				if x, ok := m.event(e); ok {
					out[i].Events = append(out[i].Events, x)
				}
			}
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		return held(m.q.ImportEvents(ctx, db.ImportEventsParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b, Cursor: cursor, Now: m.s.now()}))
	})
	if err != nil {
		return err
	}
	return m.phase(ctx, "reactions", 0, "", api.ImportReport{})
}

// event is e as the timeline here has it. A person in it is named apart
// from those here, as in a byline.
func (m *issueJob) event(e github.Event) (importEvent, bool) {
	x := importEvent{At: e.At, By: importWhoOf(e.By), Data: map[string]any{}}
	whom := func(k string) bool {
		x.Data[k] = cut(e.Whom.Login, 100)
		return e.Whom.Login != "" // a team, or an account since deleted
	}
	label := func() {
		c := strings.ToLower(e.Color)
		if !importColor.MatchString(c) {
			c = "ededed"
		}
		x.Data["label"] = map[string]any{"name": line(e.Label, 50, "label"), "color": "#" + c}
	}
	switch e.Kind {
	case "ClosedEvent":
		x.Kind = "closed"
		if r := oneOf(strings.ToLower(e.Reason), importReasons); r != nil {
			x.Data["state_reason"] = *r
		}
		if strings.EqualFold(e.CloserRepo, m.repo()) {
			if e.CloserPull > 0 {
				x.Data["pull"] = e.CloserPull
			} else if e.CloserCommit != "" {
				x.Data["commit"] = e.CloserCommit
			}
		}
	case "ReopenedEvent":
		x.Kind = "reopened"
	case "LabeledEvent", "UnlabeledEvent":
		x.Kind = "labeled"
		if e.Kind == "UnlabeledEvent" {
			x.Kind = "unlabeled"
		}
		label()
	case "RenamedTitleEvent":
		x.Kind = "renamed"
		x.Data["from"], x.Data["to"] = line(e.From, 256, "Untitled"), line(e.To, 256, "Untitled")
	case "AssignedEvent":
		x.Kind = "assigned"
		return x, whom("imported_assignee")
	case "UnassignedEvent":
		x.Kind = "unassigned"
		return x, whom("imported_assignee")
	case "MilestonedEvent":
		x.Kind = "milestoned"
		x.Data["milestone"] = line(e.Milestone, 100, "Milestone")
	case "DemilestonedEvent":
		x.Kind = "demilestoned"
		x.Data["milestone"] = line(e.Milestone, 100, "Milestone")
	case "LockedEvent":
		x.Kind = "locked"
		if r := oneOf(strings.ToLower(strings.ReplaceAll(e.Reason, "_", " ")), map[string]string{"off topic": "off_topic", "too heated": "too_heated", "resolved": "resolved", "spam": "spam"}); r != nil {
			x.Data["reason"] = *r
		}
	case "UnlockedEvent":
		x.Kind = "unlocked"
	case "BaseRefChangedEvent":
		x.Kind = "base_changed"
		x.Data["from"], x.Data["to"] = cut(e.From, 255), cut(e.To, 255)
	case "ReadyForReviewEvent":
		x.Kind = "ready_for_review"
	case "ConvertToDraftEvent":
		x.Kind = "converted_to_draft"
	case "ReviewRequestedEvent":
		x.Kind = "review_requested"
		return x, whom("imported_reviewer")
	case "ReviewRequestRemovedEvent":
		x.Kind = "review_request_removed"
		return x, whom("imported_reviewer")
	case "ReviewDismissedEvent":
		x.Kind, x.Review = "review_dismissed", e.Review
		x.Data["message"] = cut(strings.ReplaceAll(e.Message, "\x00", ""), 1000)
	default:
		return x, false
	}
	return x, true
}

// importPullSpecs are the refspecs that bring the heads of pull requests
// numbered up to last, in fetches of at most about most refs each.
func importPullSpecs(last int64, most int) [][]string {
	spec := func(s string) string { return "+refs/pull/" + s + "/head:refs/pull/" + s + "/head" }
	if last <= int64(most) {
		return [][]string{{spec("*")}}
	}
	var out [][]string
	var ones []string
	// Those whose number begins with p: p itself, then p0 to p9, and so on.
	var split func(p int64)
	split = func(p int64) {
		n := int64(0)
		for lo, hi := p, p; lo <= last; lo, hi = lo*10, hi*10+9 {
			n += min(hi, last) - lo + 1
		}
		switch {
		case n == 0:
		case n <= int64(most):
			out = append(out, []string{spec(strconv.FormatInt(p, 10) + "*")})
		default:
			ones = append(ones, spec(strconv.FormatInt(p, 10)))
			for d := range int64(10) {
				split(p*10 + d)
			}
		}
	}
	for d := int64(1); d <= 9; d++ {
		split(d)
	}
	for len(ones) > 0 {
		n := min(len(ones), 32) // gitdb's most in a fetch
		out, ones = append(out, ones[:n]), ones[n:]
	}
	return out
}
