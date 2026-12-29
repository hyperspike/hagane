package reviewer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"

	"github.com/hyperspike/hagane/client"
)

// Hagane is the API, as the task's agent.
type Hagane struct {
	c           *client.ClientWithResponses
	owner, repo string
}

// NewHagane talks to url's API with token.
func NewHagane(url, token, owner, repo string, hc *http.Client) (*Hagane, error) {
	opts := []client.ClientOption{client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+token)
		return nil
	})}
	if hc != nil {
		opts = append(opts, client.WithHTTPClient(hc))
	}
	c, err := client.NewClientWithResponses(strings.TrimRight(url, "/")+"/api/v1", opts...)
	if err != nil {
		return nil, err
	}
	return &Hagane{c: c, owner: owner, repo: repo}, nil
}

// Run reviews task c.Task's pull request and ends the task. A problem
// before the model is asked ends it failed, with the problem as its
// reason, and is returned too.
func Run(ctx context.Context, c Config, h *Hagane, newModel func(context.Context, Config) (Model, error), log io.Writer) error {
	say := func(format string, a ...any) { _, _ = fmt.Fprintf(log, format+"\n", a...) }
	fail := func(err error) error {
		say("reviewer: %v", err)
		h.complete(ctx, c.Task, false, err.Error())
		return err
	}
	if ok, why := Allowed(c.Allowed, c.Provider, c.Model); !ok {
		return fail(errors.New(why))
	}
	task, err := h.c.GetRepoAgentTaskWithResponse(ctx, h.owner, h.repo, c.Task)
	if err != nil || task.JSON200 == nil {
		return fail(fmt.Errorf("reading task #%d: %w", c.Task, apiErr(err, task)))
	}
	if task.JSON200.Issue == nil {
		return fail(fmt.Errorf("task #%d isn't about a pull request", c.Task))
	}
	n := *task.JSON200.Issue
	pr, err := h.c.GetPullWithResponse(ctx, h.owner, h.repo, n)
	if err != nil || pr.JSON200 == nil {
		if pr != nil && pr.StatusCode() == http.StatusNotFound {
			return fail(fmt.Errorf("task #%d is about #%d, which isn't a pull request", c.Task, n))
		}
		return fail(fmt.Errorf("reading pull request #%d: %w", n, apiErr(err, pr)))
	}
	p := pr.JSON200
	if p.Head.Sha == "" {
		return fail(fmt.Errorf("pull request #%d's head branch is gone", n))
	}
	three := true
	cmp, err := h.c.CompareCommitsWithResponse(ctx, h.owner, h.repo, &client.CompareCommitsParams{Base: p.Base.Ref, Head: p.Head.Sha, ThreeDot: &three})
	if err != nil || cmp.JSON200 == nil {
		return fail(fmt.Errorf("comparing #%d: %w", n, apiErr(err, cmp)))
	}
	base := cmp.JSON200.BaseId
	if cmp.JSON200.DiffBaseId != nil {
		base = *cmp.JSON200.DiffBaseId
	}
	head := cmp.JSON200.HeadId
	files, err := h.files(ctx, base, head, c.MaxFiles*2)
	if err != nil {
		return fail(fmt.Errorf("reading #%d's diff: %w", n, err))
	}
	// Files Hagane counts but didn't give: hidden from agents, or past what
	// a comparison lists.
	hidden := max(p.ChangedFiles, len(cmp.JSON200.Files)) - len(files)
	if len(files) >= c.MaxFiles*2 {
		hidden = 0 // the reviewer stopped reading, not Hagane
	}
	hidden = max(hidden, 0)
	note := ""
	if task.JSON200.Source != "review" {
		note = task.JSON200.Prompt
	}
	in := Build(p.Issue.Title, p.Issue.Body, note, files, hidden, c.MaxFiles, c.MaxBytes)
	if len(in.Shown) == 0 {
		body := Body(fmt.Sprintf("Nothing in this pull request could be reviewed: %d files, none of them text the reviewer reads.",
			len(in.Skipped)+in.Hidden), nil, in, signature(c, task.JSON200.Number))
		if err := h.review(ctx, n, head, body, nil); err != nil {
			return fail(err)
		}
		if err := h.evidence(ctx, c, n, head, Findings(body, nil, head)); err != nil {
			return fail(err)
		}
		h.complete(ctx, c.Task, true, "nothing to review")
		return nil
	}

	m, err := newModel(ctx, c)
	if err != nil {
		return fail(err)
	}
	say("reviewer: asking %s/%s about #%d: %d files, %d left out", c.Provider, c.Model, n, len(in.Shown), len(in.Skipped)+in.Hidden)
	reply, err := m.Ask(ctx, System, in.Text)
	if reply.Usage.Input+reply.Usage.Output+reply.Usage.Cached > 0 {
		// Reported whatever happened next: it was spent.
		if stop := h.usage(ctx, c, reply.Usage, say); stop != nil {
			say("reviewer: %v", stop)
			return stop
		}
	}
	if err != nil {
		return fail(fmt.Errorf("the model: %w", err))
	}
	if reply.Refused {
		return fail(fmt.Errorf("the model declined to review #%d (%s)", n, first(reply.Why, "no reason given")))
	}
	r, ok := Parse(reply.Text)
	if !ok {
		why := "its reply wasn't the JSON asked for"
		if reply.Truncated {
			why = "it ran out of tokens (REVIEWER_MAX_TOKENS)"
		}
		return fail(fmt.Errorf("the model's review of #%d couldn't be read: %s", n, why))
	}
	keep, off := Place(r, in.Shown)
	body := Body(r.Summary, off, in, signature(c, task.JSON200.Number))
	if err := h.review(ctx, n, head, body, keep); err != nil {
		return fail(err)
	}
	if err := h.evidence(ctx, c, n, head, Findings(body, keep, head)); err != nil {
		return fail(err)
	}
	summary := fmt.Sprintf("Reviewed #%d: %d line comments, %d files read, %d left out.", n, len(keep), len(in.Shown), len(in.Skipped)+in.Hidden)
	say("reviewer: %s", summary)
	h.complete(ctx, c.Task, true, summary)
	return nil
}

func signature(c Config, task int64) string {
	return fmt.Sprintf("Hagane's reviewer, task #%d, %s/%s. A comment, not an approval: weigh it as you would a colleague's.", task, c.Provider, c.Model)
}

// files reads the comparison's patches, up to limit.
func (h *Hagane) files(ctx context.Context, base, head string, limit int) ([]File, error) {
	var out []File
	var cursor *string
	for len(out) < limit {
		lim := min(100, limit-len(out))
		res, err := h.c.ListCompareFilesWithResponse(ctx, h.owner, h.repo, &client.ListCompareFilesParams{BaseId: base, HeadId: head,
			Cursor: cursor, Limit: &lim})
		if err != nil || res.JSON200 == nil {
			return nil, apiErr(err, res)
		}
		for _, f := range res.JSON200.Files {
			x := File{Path: f.Path, Status: string(f.Status), Binary: f.Binary, Truncated: f.PatchTruncated}
			if f.OldPath != nil {
				x.OldPath = *f.OldPath
			}
			if f.Patch != nil {
				x.Patch = *f.Patch
			}
			out = append(out, x)
		}
		if res.JSON200.NextCursor == nil || *res.JSON200.NextCursor == "" || len(res.JSON200.Files) == 0 {
			break
		}
		cursor = res.JSON200.NextCursor
	}
	return out, nil
}

// review posts a comment review at head. If the head moved meanwhile, it
// posts the same review without line comments, which no longer fit, and
// with them listed in the text.
func (h *Hagane) review(ctx context.Context, n int64, head, body string, comments []Comment) error {
	post := func(sha *string, body string, cs []Comment) (*client.CreatePullReviewResponse, error) {
		var drafts []client.ReviewCommentDraft
		for _, c := range cs {
			side := client.ReviewCommentDraftSide(c.Side)
			drafts = append(drafts, client.ReviewCommentDraft{Path: c.Path, Line: c.Line, Side: &side, Body: c.Body})
		}
		b := client.CreatePullReview{Event: client.ReviewEventComment, Body: &body, CommitSha: sha}
		if len(drafts) > 0 {
			b.Comments = &drafts
		}
		return h.c.CreatePullReviewWithResponse(ctx, h.owner, h.repo, n, b)
	}
	res, err := post(&head, body, comments)
	if err == nil && res.StatusCode() == http.StatusConflict {
		var b strings.Builder
		b.WriteString(body)
		fmt.Fprintf(&b, "\n\n*The branch moved while this review was written; it is of %s.*", head)
		for _, c := range comments {
			fmt.Fprintf(&b, "\n- `%s:%d`: %s", strings.ReplaceAll(c.Path, "`", "'"), c.Line, oneLine(c.Body))
		}
		res, err = post(nil, b.String(), nil)
	}
	if err != nil || res.StatusCode() != http.StatusCreated {
		return fmt.Errorf("posting the review of #%d: %w", n, apiErr(err, res))
	}
	return nil
}

// evidence publishes the findings as c.Evidence on pull request n, about
// head: a new version each review, so a ruleset's required_evidence sees
// the latest. An agent's versions are signed always, so nothing asks for
// it. The review is posted first: evidence that can't be published (the
// name is someone else's, say) fails the task, but leaves the review.
func (h *Hagane) evidence(ctx context.Context, c Config, n int64, head, body string) error {
	if c.Evidence == "" {
		return nil
	}
	typ := client.ArtifactGeneric
	desc := fmt.Sprintf("Hagane's reviewer's findings, task #%d, %s/%s.", c.Task, c.Provider, c.Model)
	res, err := h.c.PutPullArtifactWithResponse(ctx, h.owner, h.repo, n, c.Evidence, nil,
		client.PutIssueArtifact{Type: &typ, Body: &body, CommitOid: &head, Description: &desc})
	if err != nil || (res.StatusCode() != http.StatusCreated && res.StatusCode() != http.StatusOK) {
		return fmt.Errorf("publishing the findings of #%d as evidence %q: %w", n, c.Evidence, apiErr(err, res))
	}
	return nil
}

// usage reports u and its cost; an error when the report ended the task
// (its budget is spent), so the review isn't posted.
func (h *Hagane) usage(ctx context.Context, c Config, u Usage, say func(string, ...any)) error {
	cost, known := c.Cost(u)
	if !known {
		say("reviewer: no price for %s; reporting its tokens at no cost (set REVIEWER_PRICE_INPUT and REVIEWER_PRICE_OUTPUT)", u.Model)
	}
	rep := client.AgentTaskUsageReport{Model: c.Provider + "/" + u.Model, InputTokens: &u.Input, OutputTokens: &u.Output,
		CachedTokens: &u.Cached, Cost: &cost}
	res, err := h.c.ReportRepoAgentTaskUsageWithResponse(ctx, h.owner, h.repo, c.Task, rep)
	if err != nil {
		say("reviewer: reporting usage: %v", err)
		return nil
	}
	switch res.StatusCode() {
	case http.StatusOK, http.StatusCreated, http.StatusNoContent:
		task, err := h.c.GetRepoAgentTaskWithResponse(ctx, h.owner, h.repo, c.Task)
		if err == nil && task.JSON200 != nil && task.JSON200.State != "running" {
			return fmt.Errorf("the task ended when its usage was reported (%s): no review is posted", first(deref(task.JSON200.Reason), string(task.JSON200.State)))
		}
		return nil
	default:
		say("reviewer: reporting usage: %v", apiErr(nil, res))
		if res.StatusCode() == http.StatusConflict || res.StatusCode() == http.StatusForbidden {
			return errors.New("the task can't take more usage: it has ended")
		}
		return nil
	}
}

// complete ends the task; a failure to is only logged, since the run's
// end ends it too.
func (h *Hagane) complete(ctx context.Context, task int64, ok bool, summary string) {
	s := cut(summary, 3_900)
	res, err := h.c.CompleteRepoAgentTaskWithResponse(ctx, h.owner, h.repo, task, client.CompleteAgentTask{Success: ok, Summary: &s})
	if err != nil || res.StatusCode() >= 300 {
		slog.Warn("ending the task", "task", task, "err", apiErr(err, res))
	}
}

type response interface {
	StatusCode() int
}

// apiErr is err, or what a response that wasn't the one wanted said.
func apiErr(err error, r response) error {
	if err != nil {
		return err
	}
	v := reflect.ValueOf(r)
	if r == nil || v.Kind() == reflect.Pointer && v.IsNil() {
		return errors.New("no response")
	}
	msg := ""
	if f := v.Elem().FieldByName("Body"); f.IsValid() && f.Kind() == reflect.Slice {
		msg = string(f.Bytes())
	}
	return fmt.Errorf("HTTP %d %s", r.StatusCode(), strings.TrimSpace(cut(msg, 300)))
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
