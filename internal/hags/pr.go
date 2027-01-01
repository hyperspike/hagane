package hags

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	hagane "github.com/hyperspike/hagane/client"
)

// --- a pull request's checks, comments, reviews, labels and diff ---------

// pullRef is pos with a pull request's URL (…/pulls/N) taken as its
// number, as gh takes one.
func pullRef(pos []string) []string {
	if len(pos) == 1 {
		if i := strings.LastIndex(pos[0], "/pulls/"); i >= 0 {
			return []string{strings.TrimRight(pos[0][i+len("/pulls/"):], "/")}
		}
	}
	return pos
}

// branchPull is the number of the current branch's open pull request.
func (c *cmd) branchPull(rp string) (int64, error) {
	branch, err := c.git("symbolic-ref", "--quiet", "--short", "HEAD")
	if err != nil {
		return 0, errors.New("give a pull request's number (no current branch to find one by)")
	}
	var page hagane.PullPage
	if err := c.do(http.MethodGet, rp+"/pulls", url.Values{"state": {"open"}, "head": {branch}, "limit": {"2"}}, nil, &page); err != nil {
		return 0, err
	}
	switch len(page.Items) {
	case 0:
		return 0, fmt.Errorf("no open pull request from %s; give its number", branch)
	case 1:
		return page.Items[0].Number, nil
	}
	return 0, fmt.Errorf("more than one open pull request from %s; give its number", branch)
}

// check is one line of 'hags pr checks': a context's latest status, or a
// check run without one.
type check struct {
	Name string `json:"name"`
	// State is pass, fail, pending, skip, or expected: a required context
	// nothing has reported yet.
	State       string `json:"state"`
	Required    bool   `json:"required"`
	Description string `json:"description,omitempty"`
	URL         string `json:"url,omitempty"`
}

// checkReport is what 'hags pr checks' found at a pull request's head.
type checkReport struct {
	Number   int64                 `json:"number"`
	Sha      string                `json:"sha"`
	Checks   []check               `json:"checks"`
	Blockers []hagane.MergeBlocker `json:"blockers"`
}

// Exit codes of 'hags pr checks', as gh's: 1 when one fails, 8 while one
// is pending.
const (
	exitChecksFailed  = 1
	exitChecksPending = 8
)

// checks is the pull request's head's checks, with those its base's rules
// require marked (and added, as expected, when nothing has reported them).
func (c *cmd) checks(rp string, p hagane.Pull) (checkReport, error) {
	sha := p.Head.Sha
	rep := checkReport{Number: p.Number, Sha: sha, Checks: []check{}, Blockers: []hagane.MergeBlocker{}}
	if p.MergeBlockers != nil {
		rep.Blockers = *p.MergeBlockers
	}
	var rules hagane.RefRules
	if err := c.do(http.MethodGet, rp+"/rules", url.Values{"ref": {p.Base.Ref}}, nil, &rules); err != nil {
		return rep, err
	}
	required := map[string]bool{}
	for _, r := range rules.Rules {
		if r.Type != string(hagane.RequiredStatusChecks) || r.Enforcement != hagane.AppliedRuleEnforcementActive || r.Parameters == nil ||
			r.Parameters.RequiredStatusChecks == nil {
			continue
		}
		for _, rc := range *r.Parameters.RequiredStatusChecks {
			required[rc.Context] = true
		}
	}
	var st hagane.CombinedStatus
	if err := c.do(http.MethodGet, rp+"/commits/"+url.PathEscape(sha)+"/status", nil, nil, &st); err != nil {
		return rep, err
	}
	var runs hagane.CheckRunList
	if err := c.do(http.MethodGet, rp+"/commits/"+url.PathEscape(sha)+"/check-runs", nil, nil, &runs); err != nil {
		return rep, err
	}
	byID := map[string]hagane.CheckRun{}
	for _, r := range runs.CheckRuns {
		byID[r.Id.String()] = r
	}
	seen := map[string]bool{}
	for _, s := range st.Statuses {
		ch := check{Name: s.Context, Required: required[s.Context], Description: s.Description, URL: s.TargetUrl}
		switch s.State {
		case hagane.StatusSuccess:
			ch.State = "pass"
		case hagane.StatusPending:
			ch.State = "pending"
		default:
			ch.State = "fail"
		}
		if s.CheckRunId != nil {
			r, ok := byID[s.CheckRunId.String()]
			if ok && ch.URL == "" {
				ch.URL = r.DetailsUrl
			}
			delete(byID, s.CheckRunId.String())
		}
		seen[s.Context] = true
		rep.Checks = append(rep.Checks, ch)
	}
	for _, r := range runs.CheckRuns {
		if _, ok := byID[r.Id.String()]; !ok || seen[r.Name] {
			continue
		}
		ch := check{Name: r.Name, Required: required[r.Name], Description: r.Title, URL: r.DetailsUrl, State: "pending"}
		if r.Status == hagane.CheckCompleted && r.Conclusion != nil {
			switch *r.Conclusion {
			case hagane.ConclusionSuccess:
				ch.State = "pass"
			case hagane.ConclusionNeutral, hagane.ConclusionSkipped:
				ch.State = "skip"
			default:
				ch.State = "fail"
			}
		}
		seen[r.Name] = true
		rep.Checks = append(rep.Checks, ch)
	}
	for ctx := range required {
		if !seen[ctx] {
			rep.Checks = append(rep.Checks, check{Name: ctx, Required: true, State: "expected", Description: "not reported yet"})
		}
	}
	slices.SortFunc(rep.Checks, func(a, b check) int { return strings.Compare(a.Name, b.Name) })
	return rep, nil
}

// verdict is the report's exit code: 1 if a check failed, else 8 if one
// is pending or expected, else 0.
func (r checkReport) verdict() int {
	pending := false
	for _, ch := range r.Checks {
		switch ch.State {
		case "fail":
			return exitChecksFailed
		case "pending", "expected":
			pending = true
		}
	}
	if pending {
		return exitChecksPending
	}
	return 0
}

func (c *cmd) prChecks(args []string) error {
	var watch, requiredOnly, failFast bool
	interval := 10 * time.Second
	p, path, err := c.pull(args, "pr checks", true, func(fs *flag.FlagSet) {
		fs.BoolVar(&watch, "watch", false, "wait until none is pending")
		fs.DurationVar(&interval, "interval", interval, "with --watch, how long to wait between looks")
		fs.BoolVar(&failFast, "fail-fast", false, "with --watch, stop at the first failure")
		fs.BoolVar(&requiredOnly, "required", false, "only the checks the base branch's rules require")
	})
	if err != nil {
		return err
	}
	rp, _ := c.repoPath()
	var rep checkReport
	for {
		if rep, err = c.checks(rp, p); err != nil {
			return err
		}
		if requiredOnly {
			rep.Checks = slices.DeleteFunc(rep.Checks, func(ch check) bool { return !ch.Required })
		}
		waiting := countState(rep.Checks, "pending") + countState(rep.Checks, "expected")
		if !watch || waiting == 0 || failFast && rep.verdict() == exitChecksFailed {
			break
		}
		fmt.Fprintf(c.Stderr, "Waiting for %d pending checks on %.7s...\n", waiting, rep.Sha)
		select {
		case <-c.ctx.Done():
			return c.ctx.Err()
		case <-time.After(interval):
		}
		if err := c.do(http.MethodGet, path, nil, nil, &p); err != nil {
			return err
		}
	}
	if c.json {
		if err := c.printJSON(rep); err != nil {
			return err
		}
	} else {
		if len(rep.Checks) == 0 {
			fmt.Fprintln(c.Stderr, "No checks.")
		}
		tw := c.table()
		for _, ch := range rep.Checks {
			req := ""
			if ch.Required {
				req = "required"
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", ch.Name, ch.State, req, ch.Description, ch.URL)
		}
		_ = tw.Flush()
		for _, b := range rep.Blockers {
			if !b.Bypassed && !b.Evaluate {
				fmt.Fprintln(c.Stdout, "Blocked:", b.Message)
			}
		}
	}
	if v := rep.verdict(); v != 0 {
		return exitError(v)
	}
	return nil
}

func countState(cs []check, state string) int {
	n := 0
	for _, ch := range cs {
		if ch.State == state {
			n++
		}
	}
	return n
}

func (c *cmd) prComment(args []string) error {
	var body, bodyFile string
	p, _, err := c.pull(args, "pr comment", false, func(fs *flag.FlagSet) {
		fs.StringVar(&body, "body", "", "the comment (- for stdin)")
		fs.StringVar(&bodyFile, "body-file", "", "read the comment from a file (- for stdin)")
	})
	if err != nil {
		return err
	}
	b, err := c.text(body, bodyFile)
	if err != nil {
		return err
	}
	if b == nil || strings.TrimSpace(*b) == "" {
		return errors.New("--body or --body-file is required")
	}
	rp, _ := c.repoPath()
	var cm hagane.IssueComment
	if err := c.do(http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", rp, p.Number), nil, hagane.IssueCommentBody{Body: *b}, &cm); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "%s#comment-%s\n", c.page("pulls", p.Number), cm.Id)
	return nil
}

func (c *cmd) prReview(args []string) error {
	var approve, changes, comment bool
	var body, bodyFile string
	p, path, err := c.pull(args, "pr review", false, func(fs *flag.FlagSet) {
		fs.BoolVar(&approve, "approve", false, "approve it")
		fs.BoolVar(&changes, "request-changes", false, "ask for changes (needs a body)")
		fs.BoolVar(&comment, "comment", false, "comment, neither approving nor asking for changes (needs a body)")
		fs.StringVar(&body, "body", "", "the review's text (- for stdin)")
		fs.StringVar(&bodyFile, "body-file", "", "read the review's text from a file (- for stdin)")
	})
	if err != nil {
		return err
	}
	var ev hagane.CreatePullReviewEvent
	verb := ""
	n := 0
	for _, o := range []struct {
		on   bool
		ev   hagane.CreatePullReviewEvent
		verb string
	}{{approve, hagane.ReviewEventApprove, "Approved"}, {changes, hagane.ReviewEventRequestChanges, "Asked for changes to"}, {comment, hagane.ReviewEventComment, "Reviewed"}} {
		if o.on {
			ev, verb = o.ev, o.verb
			n++
		}
	}
	if n != 1 {
		return errors.New("give one of --approve, --request-changes or --comment")
	}
	b, err := c.text(body, bodyFile)
	if err != nil {
		return err
	}
	if ev != hagane.ReviewEventApprove && (b == nil || strings.TrimSpace(*b) == "") {
		return errors.New("--body or --body-file is required")
	}
	in := hagane.CreatePullReview{Event: ev, Body: b, CommitSha: &p.Head.Sha}
	if err := c.do(http.MethodPost, path+"/reviews", nil, in, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "%s #%d at %.7s.\n", verb, p.Number, p.Head.Sha)
	return nil
}

func (c *cmd) prEdit(args []string) error {
	var title, body, bodyFile, base string
	var add, remove, reviewers multi
	p, path, err := c.pull(args, "pr edit", false, func(fs *flag.FlagSet) {
		fs.StringVar(&title, "title", "", "a new title")
		fs.StringVar(&body, "body", "", "a new description (- for stdin)")
		fs.StringVar(&bodyFile, "body-file", "", "read the new description from a file (- for stdin)")
		fs.StringVar(&base, "base", "", "a new branch to merge into")
		fs.Var(&add, "add-label", "labels to add, comma-separated (again for more)")
		fs.Var(&remove, "remove-label", "labels to remove, comma-separated (again for more)")
		fs.Var(&reviewers, "add-reviewer", "logins to ask for a review, comma-separated (again for more)")
	})
	if err != nil {
		return err
	}
	b, err := c.text(body, bodyFile)
	if err != nil {
		return err
	}
	rp, _ := c.repoPath()
	changed := false
	if title != "" || b != nil || base != "" {
		in := hagane.UpdatePull{Body: b}
		if title != "" {
			in.Title = &title
		}
		if base != "" {
			in.Base = &base
		}
		if err := c.do(http.MethodPatch, path, nil, in, &p); err != nil {
			return err
		}
		changed = true
	}
	if names := split(add); len(names) > 0 {
		if err := c.do(http.MethodPost, fmt.Sprintf("%s/issues/%d/labels", rp, p.Number), nil, hagane.IssueLabelNames{Labels: names}, &p.Issue); err != nil {
			return err
		}
		changed = true
	}
	for _, name := range split(remove) {
		i := slices.IndexFunc(p.Issue.Labels, func(l hagane.Label) bool { return strings.EqualFold(l.Name, name) })
		if i < 0 {
			return fmt.Errorf("#%d has no label %q", p.Number, name)
		}
		if err := c.do(http.MethodDelete, fmt.Sprintf("%s/issues/%d/labels/%s", rp, p.Number, p.Issue.Labels[i].Id), nil, nil, &p.Issue); err != nil {
			return err
		}
		changed = true
	}
	if logins := split(reviewers); len(logins) > 0 {
		if err := c.do(http.MethodPost, path+"/requested-reviewers", nil, hagane.PullReviewerLogins{Reviewers: &logins}, nil); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return errors.New("nothing to change: give --title, --body, --base, --add-label, --remove-label or --add-reviewer")
	}
	fmt.Fprintln(c.Stdout, c.page("pulls", p.Number))
	return nil
}

// split is a repeated, comma-separated flag's values.
func split(m multi) []string {
	var out []string
	for _, v := range m {
		for s := range strings.SplitSeq(v, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (c *cmd) prDiff(args []string) error {
	var nameOnly bool
	p, _, err := c.pull(args, "pr diff", false, func(fs *flag.FlagSet) {
		fs.BoolVar(&nameOnly, "name-only", false, "only the changed files' names")
	})
	if err != nil {
		return err
	}
	head := p.Head.Sha
	if head == "" && p.MergeCommitSha != nil {
		head = *p.MergeCommitSha
	}
	if p.MergeBaseSha == "" || head == "" {
		return fmt.Errorf("#%d has no diff to show", p.Number)
	}
	rp, _ := c.repoPath()
	q := url.Values{"base_id": {p.MergeBaseSha}, "head_id": {head}, "limit": {"100"}}
	files := 0
	for {
		var page hagane.FileDiffPage
		if err := c.do(http.MethodGet, rp+"/compare/files", q, nil, &page); err != nil {
			return err
		}
		for _, f := range page.Files {
			files++
			if nameOnly {
				fmt.Fprintln(c.Stdout, f.Path)
				continue
			}
			c.writeFileDiff(f)
		}
		if page.NextCursor == nil || *page.NextCursor == "" {
			break
		}
		q.Set("cursor", *page.NextCursor)
	}
	if files == 0 {
		fmt.Fprintln(c.Stderr, "No changes.")
	}
	return nil
}

// writeFileDiff prints one file's patch as git diff does, so 'git apply'
// takes it. A patch too big to send is said so on stderr.
func (c *cmd) writeFileDiff(f hagane.FileDiff) {
	old := f.Path
	if f.OldPath != nil && *f.OldPath != "" {
		old = *f.OldPath
	}
	w := c.Stdout
	fmt.Fprintf(w, "diff --git a/%s b/%s\n", old, f.Path)
	from, to := "a/"+old, "b/"+f.Path
	switch f.Status {
	case hagane.FileDiffStatusAdded:
		fmt.Fprintln(w, "new file mode 100644")
		from = "/dev/null"
	case hagane.FileDiffStatusDeleted:
		fmt.Fprintln(w, "deleted file mode 100644")
		to = "/dev/null"
	case hagane.FileDiffStatusRenamed:
		fmt.Fprintf(w, "rename from %s\nrename to %s\n", old, f.Path)
	case hagane.FileDiffStatusCopied:
		fmt.Fprintf(w, "copy from %s\ncopy to %s\n", old, f.Path)
	}
	switch {
	case f.Binary:
		fmt.Fprintf(w, "Binary files %s and %s differ\n", from, to)
	case f.Patch != nil && *f.Patch != "":
		fmt.Fprintf(w, "--- %s\n+++ %s\n%s", from, to, *f.Patch)
		if !strings.HasSuffix(*f.Patch, "\n") {
			fmt.Fprintln(w)
		}
	case f.PatchTruncated:
		fmt.Fprintf(c.Stderr, "hags: %s's patch is too big to show (+%d −%d)\n", f.Path, f.Additions, f.Deletions)
	}
}
