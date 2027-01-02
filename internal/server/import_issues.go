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
	"github.com/hyperspike/hagane/internal/importer"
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
		Exclusive   bool   `json:"exclusive"`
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
		Secret      bool         `json:"confidential"`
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
		// GitLab's internal note: written as a confidential comment (00193).
		Confidential bool `json:"confidential"`
	}
	importReaction struct {
		Content string     `json:"content"`
		At      time.Time  `json:"at"`
		By      *importWho `json:"by"`
	}
	importReacted struct {
		Key       string           `json:"key"`
		Reactions []importReaction `json:"reactions"`
		Count     *int             `json:"count,omitempty"`
	}
	importText struct {
		Key     string  `json:"key"`
		Body    string  `json:"body"`
		Numbers []int64 `json:"numbers"`
		Closes  []int64 `json:"closes"` // those after a closing keyword
	}
)

func importWhoOf(a importer.Account) *importWho {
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
	src      importForge
	counts   *importer.Counts // before the listing, when this worker saw it
	noIssues bool             // turned off there: pull requests are listed all the same
}

func (j *importJob) metadata(ctx context.Context) error {
	m, err := j.issueSource(ctx)
	if err != nil {
		return err
	}
	steps := []struct {
		phase string
		do    func(context.Context) error
	}{{"labels", m.labels}, {"issues", m.issues}, {"comments", m.comments}, {"pulls", m.pulls}, {"events", m.events}, {"reactions", m.reactions}, {"refs", m.references},
		{"planning", m.planning}}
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

// issueSource is what the issues' phases read: GitHub's repo, or GitLab's
// project once the import's every project has its numbers.
func (j *importJob) issueSource(ctx context.Context) (*issueJob, error) {
	if j.c.Kind == "gitlab" {
		c, p, _, err := j.gitlab(ctx)
		if err != nil {
			return nil, err
		}
		g := j.gitlabRepoOf(c, p)
		if err := g.waits(ctx); err != nil {
			return nil, err
		}
		return &issueJob{importJob: j, src: g, noIssues: g.noIssues}, nil
	}
	if giteaKind(j.c.Kind) {
		return j.giteaSource(ctx)
	}
	c, r, _, err := j.source(ctx, map[string]string{"issues": "read", "metadata": "read", "pull_requests": "read"})
	if err != nil {
		return nil, err
	}
	owner, name, _ := strings.Cut(r.FullName, "/")
	g := &githubRepo{c: c, owner: owner, name: name, siblings: map[string]string{}, job: j}
	rows, err := j.q.ImportSiblings(ctx, db.ImportSiblingsParams{ID: j.c.ID, Lease: j.c.Lease})
	if err != nil {
		return nil, err
	}
	for _, x := range rows {
		g.siblings[strings.ToLower(x.Source)] = x.Name
	}
	return &issueJob{importJob: j, src: g, noIssues: !r.HasIssues}, nil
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

// text is a body from there as it is kept here, on the issue of that number.
func (m *issueJob) text(ctx context.Context, body string, number int64) (string, error) {
	body, err := m.src.Text(ctx, body)
	if err != nil {
		return "", err
	}
	return m.fit(ctx, body, number)
}

func (m *issueJob) fit(ctx context.Context, body string, number int64) (string, error) {
	if len(body) <= importer.MaxBody { // bytes, so no more characters
		return body, nil
	}
	url, err := m.src.URL(ctx, number)
	return importer.Fit(body, m.src.Name(), url), err
}

// importGone says whether err means that a thing isn't there any more.
func importGone(err error) bool {
	switch importer.Status(err) {
	case http.StatusMovedPermanently, http.StatusNotFound, http.StatusGone:
		return true
	}
	return false
}

// --- labels and milestones: few enough to be written whole ---

func (m *issueJob) labels(ctx context.Context) error {
	n, err := m.src.Counts(ctx)
	if err != nil {
		return err
	}
	m.counts = &n
	if err := held(m.q.ImportLastNumber(ctx, db.ImportLastNumberParams{ID: m.c.ID, Lease: m.c.Lease, N: n.Last})); err != nil {
		return err
	}
	ls, err := m.src.Labels(ctx)
	if err != nil {
		return err
	}
	labels := make([]importLabel, len(ls))
	for i, l := range ls {
		color := strings.ToLower(l.Color)
		if !importColor.MatchString(color) {
			color = "ededed"
		}
		labels[i] = importLabel{ID: l.ID, Name: line(l.Name, 50, "label"), Color: "#" + color, Description: line(l.Description, 200, ""), Exclusive: l.Exclusive}
	}
	ms, err := m.src.Milestones(ctx)
	if err != nil && importer.Status(err) != http.StatusGone {
		return err
	}
	milestones := make([]importMilestone, len(ms))
	for i, x := range ms {
		y := importMilestone{ID: x.ID, Title: line(x.Title, 100, "Milestone"), Description: cut(strings.ReplaceAll(x.Description, "\x00", ""), 10000),
			State: "open", CreatedAt: x.Created, UpdatedAt: x.Updated}
		if x.Due != "" {
			y.DueOn = &x.Due
		}
		if x.Closed {
			y.State, y.ClosedAt = "closed", or(x.ClosedAt, x.Updated)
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

func (m *issueJob) writeIssues(ctx context.Context, is []importer.Issue, cursor string) error {
	if err := m.stage(ctx, is); err != nil {
		return err
	}
	rows := []importIssue{}
	for _, i := range is {
		body, err := m.text(ctx, i.Body, i.Number)
		if err != nil {
			return err
		}
		r := importIssue{ID: i.ID, Node: i.Node, Number: i.Number, Pull: i.Pull, Secret: i.Confidential, Title: line(i.Title, 256, "Untitled"), Body: body,
			State: "open", StateReason: oneOf(i.Reason, importReasons), Author: importWhoOf(i.Author), Labels: append([]string{}, i.Labels...), Assignees: []*importWho{},
			Locked: i.Locked, CreatedAt: i.Created, UpdatedAt: i.Updated, Comments: i.Comments, Reactions: i.Reactions}
		if i.Closed {
			r.State, r.ClosedAt, r.ClosedBy = "closed", or(i.ClosedAt, i.Updated), importWhoOf(i.ClosedBy)
		}
		if i.Locked {
			r.LockReason = oneOf(i.LockReason, importLocks)
		}
		if i.Milestone != "" {
			r.Milestone = &i.Milestone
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
		var is []importer.Issue
		if is, next, err = m.src.IssuesPage(ctx, next); err != nil {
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
	after, err := m.src.Counts(ctx)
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
			return importFatal(fmt.Sprintf("%s says it has %d %s, and listed %d. Try again.", m.src.Name(), x.after, x.what, x.saw))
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
		i, err := m.src.Issue(ctx, r.Number)
		if importGone(err) {
			gone = append(gone, r)
			continue
		}
		if err != nil {
			return err
		}
		if err := m.writeIssues(ctx, []importer.Issue{i}, ""); err != nil {
			return err
		}
	}
	if len(gone) == 0 {
		return nil
	}
	// A repo renamed or hidden just now answers the same for every issue.
	if err := m.src.There(ctx); err != nil {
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
func (m *issueJob) writeComments(ctx context.Context, cs []importer.Comment, number int64, cursor string) ([]string, error) {
	rows, ids := make([]importComment, len(cs)), make([]string, len(cs))
	for k, c := range cs {
		n := number
		if n == 0 {
			n = c.Number
		}
		body, err := m.text(ctx, c.Body, n)
		if err != nil {
			return nil, err
		}
		if strings.TrimSpace(body) == "" {
			body = "*No text.*" // a comment has some here
		}
		ids[k] = c.ID
		rows[k] = importComment{ID: ids[k], Node: c.Node, Number: n, Body: body, Author: importWhoOf(c.By), CreatedAt: c.Created, UpdatedAt: c.Updated, Reactions: c.Reactions,
			Confidential: c.Confidential}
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
		var cs []importer.Comment
		var listed bool
		cs, next, listed, err = m.src.CommentsPage(ctx, next)
		if importer.Status(err) == http.StatusNotFound && p.CommentsSource == 0 {
			break // neither issues nor pull requests are turned on
		}
		if err != nil {
			return err
		}
		if !listed {
			if err := m.commentsByIssue(ctx); err != nil {
				return err
			}
			break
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
			if err := m.commentsOf(ctx, n, ""); err != nil {
				return err
			}
		}
	}
	if p, err = m.progress(ctx); err != nil {
		return err
	}
	return m.phase(ctx, "pulls", 0, "", api.ImportReport{Comments: &api.ImportCount{Source: int(p.CommentsSource), Arrived: int(p.Comments)}})
}

// commentsOf brings the comments of one issue, and removes the others it
// has here.
func (m *issueJob) commentsOf(ctx context.Context, n int64, cursor string) error {
	cs, withheld, err := m.src.Comments(ctx, n)
	if s := importer.Status(err); s == http.StatusNotFound || s == http.StatusGone { // deleted just now
		cs, err = nil, nil
	}
	if err != nil {
		return err
	}
	if _, err := m.q.ImportWithheld(ctx, db.ImportWithheldParams{ID: m.c.ID, Lease: m.c.Lease, Number: n, N: int32(withheld)}); err != nil { // #nosec G115 -- withheld counts the notes of one issue read into memory
		return err
	}
	ids, err := m.writeComments(ctx, cs, n, cursor)
	if err != nil {
		return err
	}
	return held(m.q.ImportEven(ctx, db.ImportEvenParams{ID: m.c.ID, Lease: m.c.Lease, Number: n, Ids: ids, Now: m.s.now()}))
}

// commentsByIssue asks for every issue's own, whatever its count: an edit
// changes none.
func (m *issueJob) commentsByIssue(ctx context.Context) error {
	return m.walk(ctx, false, importUnevens, func(rows []db.ImportNodesRow, _ []string, _ string) error {
		for _, r := range rows {
			if err := m.commentsOf(ctx, r.Number, strconv.FormatInt(r.Number, 10)); err != nil {
				return err
			}
		}
		return nil
	})
}

// --- reactions, and references ---

func (m *issueJob) reactions(ctx context.Context) error {
	p, err := m.progress(ctx)
	if err != nil {
		return err
	}
	_, _, most := m.src.Most()
	for after := p.Cursor; ; {
		rows, err := m.q.ImportReacted(ctx, db.ImportReactedParams{ID: m.c.ID, Lease: m.c.Lease, After: after, Lim: int32(most)}) // #nosec G115 -- most is a source's batch size, at most 50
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
			if found[i].count >= 0 {
				out[i].Count = &found[i].count
			}
			for _, x := range found[i].list {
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
		named, all := make([][]importer.Named, len(rows)), []int64{}
		for i, r := range rows {
			named[i] = importer.Numbers(r.Body)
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
		urls := map[int64]string{}
		for _, n := range all {
			if !here[n] && urls[n] == "" {
				if urls[n], err = m.src.URL(ctx, n); err != nil {
					return err
				}
			}
		}
		out := make([]importText, len(rows))
		for i, r := range rows {
			body, err := m.fit(ctx, importer.Link(r.Body, func(n int64) string { return urls[n] }, func(n int64) bool { return here[n] }), r.Number)
			if err != nil {
				return err
			}
			out[i] = importText{Key: r.Key, Numbers: []int64{}, Closes: []int64{}, Body: body}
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
	return m.phase(ctx, "planning", 0, "", api.ImportReport{})
}
