package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer/github"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Issues, and what goes with them (docs/design/importers.md §4-§6). Each
// page is written in one transaction with the cursor after it, so a worker
// that takes over repeats a page at most, and a page written twice changes
// nothing. Nothing here makes an event: 00113's functions write the rows.
//
// Every run lists everything, as GitHub doesn't say what was deleted. Only
// what has changed is written.

const (
	importTexts   = 200 // read at once for their references
	importUnevens = 100
)

// The rows 00113's functions take.
type (
	importWho struct {
		ID    string `json:"id"`
		Login string `json:"login"`
		URL   string `json:"url"`
	}
	importLabel struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Color       string `json:"color"`
		Description string `json:"description"`
	}
	importMilestone struct {
		ID          string     `json:"id"`
		Title       string     `json:"title"`
		Description string     `json:"description"`
		DueOn       *string    `json:"due_on"`
		State       string     `json:"state"`
		ClosedAt    *time.Time `json:"closed_at"`
		CreatedAt   time.Time  `json:"created_at"`
		UpdatedAt   time.Time  `json:"updated_at"`
	}
	importIssue struct {
		ID          string       `json:"id"`
		Node        string       `json:"node"`
		Number      int64        `json:"number"`
		Pull        bool         `json:"pull"`
		Title       string       `json:"title"`
		Body        string       `json:"body"`
		State       string       `json:"state"`
		StateReason *string      `json:"state_reason"`
		Author      *importWho   `json:"author"`
		ClosedBy    *importWho   `json:"closed_by"`
		Labels      []string     `json:"labels"`
		Milestone   *string      `json:"milestone"`
		Assignees   []*importWho `json:"assignees"`
		Locked      bool         `json:"locked"`
		LockReason  *string      `json:"lock_reason"`
		CreatedAt   time.Time    `json:"created_at"`
		UpdatedAt   time.Time    `json:"updated_at"`
		ClosedAt    *time.Time   `json:"closed_at"`
		Comments    int          `json:"comments"`
		Reactions   int          `json:"reactions"`
	}
	importComment struct {
		ID        string     `json:"id"`
		Node      string     `json:"node"`
		Number    int64      `json:"number"`
		Body      string     `json:"body"`
		Author    *importWho `json:"author"`
		CreatedAt time.Time  `json:"created_at"`
		UpdatedAt time.Time  `json:"updated_at"`
		Reactions int        `json:"reactions"`
	}
	importReaction struct {
		Content string     `json:"content"`
		At      time.Time  `json:"at"`
		By      *importWho `json:"by"`
	}
	importReacted struct {
		Key       string           `json:"key"`
		Reactions []importReaction `json:"reactions"`
	}
	importText struct {
		Key     string  `json:"key"`
		Body    string  `json:"body"`
		Numbers []int64 `json:"numbers"`
		Closes  []int64 `json:"closes"` // those after a closing keyword
	}
)

func importWhoOf(a github.Account) *importWho {
	if a.ID == 0 || a.Login == "" {
		return nil
	}
	w := &importWho{ID: strconv.FormatInt(a.ID, 10), Login: cut(a.Login, 100)}
	if strings.HasPrefix(a.URL, "https://") || strings.HasPrefix(a.URL, "http://") { // shown as a link
		w.URL = a.URL
	}
	return w
}

// line is s on one line, of at most n characters, and never empty.
func line(s string, n int, or string) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
	if s == "" {
		return or
	}
	return cut(s, n)
}

func oneOf(s string, of map[string]string) *string {
	if v, ok := of[s]; ok {
		return &v
	}
	return nil
}

var (
	importReasons = map[string]string{"completed": "completed", "not_planned": "not_planned", "duplicate": "duplicate", "reopened": "reopened"}
	importLocks   = map[string]string{"off-topic": "off_topic", "too heated": "too_heated", "resolved": "resolved", "spam": "spam"}
	importColor   = regexp.MustCompile(`^[0-9a-f]{6}$`)
)

// issueJob brings one repo's issues.
type issueJob struct {
	*importJob
	src         *github.Client
	owner, name string
	counts      *github.Counts    // before the listing, when this worker saw it
	siblings    map[string]string // the import's other repos: a name there, in lower case, to the one here
	noIssues    bool              // turned off there: pull requests are listed all the same
}

func (j *importJob) metadata(ctx context.Context) error {
	c, r, _, err := j.source(ctx, map[string]string{"issues": "read", "metadata": "read", "pull_requests": "read"})
	if err != nil {
		return err
	}
	owner, name, _ := strings.Cut(r.FullName, "/")
	m := &issueJob{importJob: j, src: c, owner: owner, name: name, noIssues: !r.HasIssues, siblings: map[string]string{}}
	rows, err := j.q.ImportSiblings(ctx, db.ImportSiblingsParams{ID: j.c.ID, Lease: j.c.Lease})
	if err != nil {
		return err
	}
	for _, x := range rows {
		m.siblings[strings.ToLower(x.Source)] = x.Name
	}
	steps := []struct {
		phase string
		do    func(context.Context) error
	}{{"labels", m.labels}, {"issues", m.issues}, {"comments", m.comments}, {"pulls", m.pulls}, {"events", m.events}, {"reactions", m.reactions}, {"refs", m.references}}
	for _, s := range steps {
		if j.c.Phase != s.phase {
			continue
		}
		if err := s.do(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (m *issueJob) repo() string { return m.owner + "/" + m.name }

func (m *issueJob) url(number int64) string {
	return fmt.Sprintf("%s/%s/issues/%d", m.src.Host.Web(), m.repo(), number)
}

func (m *issueJob) progress(ctx context.Context) (db.ImportProgressRow, error) {
	rows, err := m.q.ImportProgress(ctx, db.ImportProgressParams{ID: m.c.ID, Lease: m.c.Lease})
	if err == nil && len(rows) == 0 {
		err = errImportLost
	}
	if err != nil {
		return db.ImportProgressRow{}, err
	}
	return rows[0], nil
}

func (m *issueJob) text(body string, number int64) string {
	return github.Fit(github.Localize(body, m.src.Host, m.repo(), func(r string) string { return m.siblings[strings.ToLower(r)] }), m.url(number))
}

// --- labels and milestones: few enough to be written whole ---

func (m *issueJob) labels(ctx context.Context) error {
	n, err := m.src.Counts(ctx, m.owner, m.name)
	if err != nil {
		return err
	}
	m.counts = &n
	if err := held(m.q.ImportLastNumber(ctx, db.ImportLastNumberParams{ID: m.c.ID, Lease: m.c.Lease, N: n.Last})); err != nil {
		return err
	}
	ls, err := m.src.Labels(ctx, m.owner, m.name)
	if err != nil {
		return err
	}
	labels := make([]importLabel, len(ls))
	for i, l := range ls {
		color := strings.ToLower(l.Color)
		if !importColor.MatchString(color) {
			color = "ededed"
		}
		labels[i] = importLabel{ID: strconv.FormatInt(l.ID, 10), Name: line(l.Name, 50, "label"), Color: "#" + color, Description: line(l.Description, 200, "")}
	}
	ms, err := m.src.Milestones(ctx, m.owner, m.name)
	if err != nil && github.Status(err) != http.StatusGone {
		return err
	}
	milestones := make([]importMilestone, len(ms))
	for i, x := range ms {
		y := importMilestone{ID: strconv.FormatInt(x.ID, 10), Title: line(x.Title, 100, "Milestone"), Description: cut(strings.ReplaceAll(x.Description, "\x00", ""), 10000),
			State: "open", CreatedAt: x.CreatedAt, UpdatedAt: x.UpdatedAt}
		if x.DueOn != nil {
			d := x.DueOn.UTC().Format(time.DateOnly)
			y.DueOn = &d
		}
		if x.State == "closed" {
			y.State, y.ClosedAt = "closed", or(x.ClosedAt, x.UpdatedAt)
		}
		milestones[i] = y
	}
	lb, err := json.Marshal(labels)
	if err != nil {
		return err
	}
	mb, err := json.Marshal(milestones)
	if err != nil {
		return err
	}
	ln, err := m.q.ImportLabels(ctx, db.ImportLabelsParams{ID: m.c.ID, Lease: m.c.Lease, Rows: lb, Now: m.s.now()})
	if err := held(ln >= 0, err); err != nil {
		return err
	}
	mn, err := m.q.ImportMilestones(ctx, db.ImportMilestonesParams{ID: m.c.ID, Lease: m.c.Lease, Rows: mb, Now: m.s.now()})
	if err := held(mn >= 0, err); err != nil {
		return err
	}
	return m.phase(ctx, "issues", 0, "", api.ImportReport{Labels: &api.ImportCount{Source: len(ls), Arrived: int(ln)},
		Milestones: &api.ImportCount{Source: len(ms), Arrived: int(mn)}})
}

func or(t *time.Time, other time.Time) *time.Time {
	if t == nil {
		return &other
	}
	return t
}

// --- issues ---

func (m *issueJob) writeIssues(ctx context.Context, is []github.Issue, cursor string) error {
	rows := []importIssue{}
	for _, i := range is {
		r := importIssue{ID: strconv.FormatInt(i.ID, 10), Node: i.NodeID, Number: i.Number, Pull: i.IsPull(), Title: line(i.Title, 256, "Untitled"), Body: m.text(i.Body, i.Number),
			State: "open", StateReason: oneOf(i.StateReason, importReasons), Author: importWhoOf(i.User), Labels: []string{}, Assignees: []*importWho{},
			Locked: i.Locked, CreatedAt: i.CreatedAt, UpdatedAt: i.UpdatedAt, Comments: i.Comments, Reactions: i.Reactions.Total}
		if i.State == "closed" {
			r.State, r.ClosedAt, r.ClosedBy = "closed", or(i.ClosedAt, i.UpdatedAt), importWhoOf(i.ClosedBy)
		}
		if i.Locked {
			r.LockReason = oneOf(i.LockReason, importLocks)
		}
		for _, l := range i.Labels {
			r.Labels = append(r.Labels, strconv.FormatInt(l.ID, 10))
		}
		if i.Milestone != nil {
			id := strconv.FormatInt(i.Milestone.ID, 10)
			r.Milestone = &id
		}
		for _, a := range i.Assignees {
			if w := importWhoOf(a); w != nil {
				r.Assignees = append(r.Assignees, w)
			}
		}
		rows = append(rows, r)
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	return held(m.q.ImportIssues(ctx, db.ImportIssuesParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b, Cursor: cursor, Now: m.s.now()}))
}

func (m *issueJob) issues(ctx context.Context) error {
	p, err := m.progress(ctx)
	if err != nil {
		return err
	}
	for next := p.Cursor; ; {
		var is []github.Issue
		if is, next, err = m.src.IssuesPage(ctx, m.owner, m.name, next); err != nil {
			return err
		}
		if err := m.writeIssues(ctx, is, next); err != nil {
			return err
		}
		if next == "" {
			break
		}
	}
	if err := m.unseen(ctx); err != nil {
		return err
	}
	after, err := m.src.Counts(ctx, m.owner, m.name)
	if err != nil {
		return err
	}
	if p, err = m.progress(ctx); err != nil {
		return err
	}
	// One made or deleted meanwhile is in one count and not the other.
	if m.noIssues {
		after.Issues = 0 // it may still count those from before
	}
	before := after
	if m.counts != nil {
		before = *m.counts
	}
	for _, x := range []struct {
		what               string
		before, after, saw int
	}{{"issues", before.Issues, after.Issues, int(p.Seen)}, {"pull requests", before.Pulls, after.Pulls, int(p.SeenPulls)}} {
		if x.saw < min(x.before, x.after) {
			return importFatal(fmt.Sprintf("GitHub says it has %d %s, and listed %d. Try again.", x.after, x.what, x.saw))
		}
	}
	if err := held(m.q.ImportLastNumber(ctx, db.ImportLastNumberParams{ID: m.c.ID, Lease: m.c.Lease, N: after.Last})); err != nil {
		return err
	}
	return m.phase(ctx, "comments", 0, "", api.ImportReport{Issues: &api.ImportCount{Source: after.Issues, Arrived: int(p.Issues)},
		Pulls: &api.ImportCount{Source: after.Pulls, Arrived: int(p.Pulls)}})
}

// unseen looks at each issue that came before and wasn't listed now. It
// was deleted or moved away, or the listing slipped by one as another was
// deleted.
func (m *issueJob) unseen(ctx context.Context) error {
	rows, err := m.q.ImportUnseen(ctx, db.ImportUnseenParams{ID: m.c.ID, Lease: m.c.Lease})
	if err != nil {
		return err
	}
	var gone []db.ImportUnseenRow
	for _, r := range rows {
		i, err := m.src.Issue(ctx, m.owner, m.name, r.Number)
		switch github.Status(err) {
		case http.StatusMovedPermanently, http.StatusNotFound, http.StatusGone:
			gone = append(gone, r)
			continue
		}
		if err != nil {
			return err
		}
		if err := m.writeIssues(ctx, []github.Issue{i}, ""); err != nil {
			return err
		}
	}
	if len(gone) == 0 {
		return nil
	}
	// A repo renamed or hidden just now answers the same for every issue.
	if _, err := m.src.Repo(ctx, m.owner, m.name); err != nil {
		return err
	}
	for _, r := range gone {
		if err := held(m.q.ImportGone(ctx, db.ImportGoneParams{ID: m.c.ID, Lease: m.c.Lease, SourceID: r.SourceID, Now: m.s.now()})); err != nil {
			return err
		}
	}
	return nil
}

// --- comments ---

// writeComments writes a page. number is the issue's, or 0 when each
// comment says its own.
func (m *issueJob) writeComments(ctx context.Context, cs []github.Comment, number int64, cursor string) ([]string, error) {
	rows, ids := make([]importComment, len(cs)), make([]string, len(cs))
	for k, c := range cs {
		n := number
		if n == 0 {
			n = c.Number()
		}
		body := m.text(c.Body, n)
		if strings.TrimSpace(body) == "" {
			body = "*No text.*" // a comment has some here
		}
		ids[k] = strconv.FormatInt(c.ID, 10)
		rows[k] = importComment{ID: ids[k], Node: c.NodeID, Number: n, Body: body, Author: importWhoOf(c.User), CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt,
			Reactions: c.Reactions.Total}
	}
	b, err := json.Marshal(rows)
	if err != nil {
		return nil, err
	}
	return ids, held(m.q.ImportComments(ctx, db.ImportCommentsParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b, Cursor: cursor, Now: m.s.now()}))
}

// comments reads the whole repo's in one listing, then each issue's own
// where the listing doesn't add up to what the issue said.
func (m *issueJob) comments(ctx context.Context) error {
	p, err := m.progress(ctx)
	if err != nil {
		return err
	}
	for next := p.Cursor; ; {
		var cs []github.Comment
		cs, next, err = m.src.CommentsPage(ctx, m.owner, m.name, next)
		if github.Status(err) == http.StatusNotFound && p.CommentsSource == 0 {
			break // neither issues nor pull requests are turned on
		}
		if err != nil {
			return err
		}
		if _, err := m.writeComments(ctx, cs, 0, next); err != nil {
			return err
		}
		if next == "" {
			break
		}
	}
	done := map[int64]bool{}
	for {
		rows, err := m.q.ImportUneven(ctx, db.ImportUnevenParams{ID: m.c.ID, Lease: m.c.Lease, Lim: importUnevens})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, n := range rows {
			if done[n] {
				return importFatal(fmt.Sprintf("The comments on issue %d don't add up. Try again.", n))
			}
			done[n] = true
			cs, err := m.src.IssueComments(ctx, m.owner, m.name, n)
			if s := github.Status(err); s == http.StatusNotFound || s == http.StatusGone { // deleted just now
				cs, err = nil, nil
			}
			if err != nil {
				return err
			}
			ids, err := m.writeComments(ctx, cs, n, "")
			if err != nil {
				return err
			}
			if err := held(m.q.ImportEven(ctx, db.ImportEvenParams{ID: m.c.ID, Lease: m.c.Lease, Number: n, Ids: ids, Now: m.s.now()})); err != nil {
				return err
			}
		}
	}
	if p, err = m.progress(ctx); err != nil {
		return err
	}
	return m.phase(ctx, "pulls", 0, "", api.ImportReport{Comments: &api.ImportCount{Source: int(p.CommentsSource), Arrived: int(p.Comments)}})
}

// --- reactions, and references ---

func (m *issueJob) reactions(ctx context.Context) error {
	p, err := m.progress(ctx)
	if err != nil {
		return err
	}
	for after := p.Cursor; ; {
		rows, err := m.q.ImportReacted(ctx, db.ImportReactedParams{ID: m.c.ID, Lease: m.c.Lease, After: after, Lim: github.MaxNodes})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		nodes := make([]string, len(rows))
		for i, r := range rows {
			nodes[i] = r.Node
		}
		found, err := m.src.Reactions(ctx, nodes)
		if err != nil {
			return err
		}
		out := make([]importReacted, len(rows))
		for i, r := range rows {
			out[i] = importReacted{Key: r.Key, Reactions: []importReaction{}}
			for _, x := range found[r.Node] {
				out[i].Reactions = append(out[i].Reactions, importReaction{Content: x.Content, At: x.At, By: importWhoOf(x.By)})
			}
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		after = rows[len(rows)-1].Key
		if err := held(m.q.ImportReactions(ctx, db.ImportReactionsParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b, Cursor: after, Now: m.s.now()})); err != nil {
			return err
		}
	}
	if p, err = m.progress(ctx); err != nil {
		return err
	}
	return m.phase(ctx, "refs", 0, "", api.ImportReport{Reactions: &api.ImportCount{Source: int(p.ReactionsSource), Arrived: int(p.Reactions)}})
}

// references goes over the texts once every issue is here: #12 may name
// one that came later, or one that won't come.
func (m *issueJob) references(ctx context.Context) error {
	for {
		rows, err := m.q.ImportUnlinked(ctx, db.ImportUnlinkedParams{ID: m.c.ID, Lease: m.c.Lease, Lim: importTexts})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		named, all := make([][]github.Named, len(rows)), []int64{}
		for i, r := range rows {
			named[i] = github.Numbers(r.Body)
			for _, n := range named[i] {
				all = append(all, n.Number)
			}
		}
		found, err := m.q.ImportNumbers(ctx, db.ImportNumbersParams{ID: m.c.ID, Lease: m.c.Lease, Numbers: all})
		if err != nil {
			return err
		}
		here := map[int64]bool{}
		for _, n := range found {
			here[n] = true
		}
		out := make([]importText, len(rows))
		for i, r := range rows {
			out[i] = importText{Key: r.Key, Numbers: []int64{}, Closes: []int64{},
				Body: github.Fit(github.Link(r.Body, m.src.Host, m.repo(), func(n int64) bool { return here[n] }), m.url(r.Number))}
			for _, n := range named[i] {
				if here[n.Number] {
					out[i].Numbers = append(out[i].Numbers, n.Number)
					if n.Closes {
						out[i].Closes = append(out[i].Closes, n.Number)
					}
				}
			}
		}
		b, err := json.Marshal(out)
		if err != nil {
			return err
		}
		if err := held(m.q.ImportLink(ctx, db.ImportLinkParams{ID: m.c.ID, Lease: m.c.Lease, Rows: b, Now: m.s.now()})); err != nil {
			return err
		}
	}
	return m.phase(ctx, "lfs", 0, "", api.ImportReport{})
}
