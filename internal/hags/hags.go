// Package hags is the commands of Hagane's own CLI (docs/design/everyday.md,
// D13): issues, pull requests, runs, releases, projects, chat, the wiki
// and the raw API, for the repository a checkout's remote names. They run
// in hagsd, the per-user daemon, which hags (the small binary people type)
// hands its command line to, or in hagsd's own process when no daemon can
// be used.
package hags

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	hagane "github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/client"
)

// Usage is hags' commands.
const Usage = `usage: hags <command> [flags]

  issue list|view|create|close|reopen|comment|evidence
  pr list|view|create|merge|checkout|checks|comment|review|edit|diff|evidence
    with no NUMBER, view, merge, checks, comment, review, edit and diff
    take the current branch's open pull request
    checks exits 1 when one fails, 8 while one is pending
    evidence list|view|publish|download|delete|verify NUMBER [NAME]
  run list|view|rerun
  workflow lint [--ref REF] [FILE]...
  release list|view|create|upload
    create TAG [FILE]... and upload TAG FILE... attach files
  repo view
  project list|view|item-add
  chat list|read|send
  wiki list|view|edit
  api [-X METHOD] PATH [-f key=value]... [--input FILE]
  auth login|status|logout   login with no token piped in signs in in a browser
  completion bash|zsh|fish

Each takes --repo OWNER/REPO (default: HAGANE_REPO, else the git remote on
HAGANE_URL's host) and, where it lists or shows, --json. A body or notes
flag of - reads stdin.

  mcp        serve Hagane's MCP tools to an agent host, on stdio
  hook-guard Claude Code's hook command
  daemon     status|list|add|remove|stop: the per-user daemon, hagsd

Settings: HAGANE_URL and HAGANE_TOKEN (or 'hags auth login', which keeps
them in the daemon's config file, mode 0600), HAGANE_CA_FILE.`

// Call is one command: the daemon's CommandCall, or hagsd's own process.
type Call = client.CommandCall

// Run runs call's command and returns its exit code.
func Run(ctx context.Context, call Call, userAgent string) int {
	c := &cmd{Call: call, ctx: ctx, ua: userAgent}
	if call.Getenv == nil {
		c.Getenv = func(string) string { return "" }
	}
	err := c.run(call.Args)
	var ex exitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ex):
		return int(ex)
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintln(c.Stderr, Usage)
		return 2
	}
	fmt.Fprintln(c.Stderr, "hags:", err)
	return 1
}

var errUsage = errors.New("usage")

// exitError ends a command with a code and nothing more said.
type exitError int

func (e exitError) Error() string { return "exit " + strconv.Itoa(int(e)) }

type cmd struct {
	Call
	ctx context.Context
	ua  string

	repo  string // --repo
	json  bool   // --json
	owner string
	name  string
	// header goes on every request (Approval-Id).
	header http.Header
	// seen is told of each flag set made, for completion (flagsOf).
	seen func(*flag.FlagSet)
}

func (c *cmd) run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	if args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprintln(c.Stdout, Usage)
		return nil
	}
	sub := ""
	if len(args) > 1 {
		sub = args[1]
	}
	if k := find(args[0], sub); k != nil && k.run != nil {
		if k.sub == "" {
			return k.run(c, args[1:])
		}
		return k.run(c, args[2:])
	}
	return errUsage
}

// flags is a command's flag set, with --repo and --json where asked for.
func (c *cmd) flags(name string, repo, asJSON bool) *flag.FlagSet {
	fs := flag.NewFlagSet("hags "+name, flag.ContinueOnError)
	fs.SetOutput(c.Stderr)
	if repo {
		fs.StringVar(&c.repo, "repo", "", "the repository on Hagane, as owner/repo")
	}
	if asJSON {
		fs.BoolVar(&c.json, "json", false, "print the API's JSON")
	}
	if c.seen != nil {
		c.seen(fs)
	}
	return fs
}

// parse parses flags anywhere among args, returning the others.
func parse(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		if fs.NArg() == 0 {
			return pos, nil
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
}

type multi []string

func (m *multi) String() string     { return strings.Join(*m, ",") }
func (m *multi) Set(v string) error { *m = append(*m, v); return nil }

// number is the one positional argument, an issue's or run's number.
func number(pos []string, what string) (int64, error) {
	if len(pos) != 1 {
		return 0, fmt.Errorf("give one %s number", what)
	}
	n, err := strconv.ParseInt(strings.TrimPrefix(pos[0], "#"), 10, 64)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%q isn't a %s number", pos[0], what)
	}
	return n, nil
}

// path is a file named on the command line, from the call's directory.
func (c *cmd) path(p string) string {
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.Dir, p)
	}
	return p
}

// text is a body flag's text: itself, a file's, or stdin's for "-".
func (c *cmd) text(v, file string) (*string, error) {
	switch {
	case file == "-":
		s := string(c.Stdin)
		return &s, nil
	case file != "":
		b, err := os.ReadFile(c.path(file)) //nolint:gosec // G304: the user's own file, named on their command line
		if err != nil {
			return nil, err
		}
		s := string(b)
		return &s, nil
	case v == "-":
		s := string(c.Stdin)
		return &s, nil
	case v != "":
		return &v, nil
	}
	return nil, nil
}

// --- the API -----------------------------------------------------------

func (c *cmd) base() (string, error) {
	u := strings.TrimRight(c.Getenv("HAGANE_URL"), "/")
	if u == "" {
		return "", errors.New("no Hagane: set HAGANE_URL, or run 'hags auth login --url URL'")
	}
	return u, nil
}

func (c *cmd) http() (*http.Client, error) {
	rt, err := client.TransportWithCA(c.Getenv("HAGANE_CA_FILE"))
	if err != nil {
		return nil, err
	}
	return &http.Client{Timeout: 2 * time.Minute, Transport: rt}, nil
}

// APIError is a response other than the one wanted.
type APIError struct {
	Status int
	Title  string
	Detail string
	Body   []byte
}

func (e *APIError) Error() string {
	msg := strings.TrimSpace(e.Detail)
	if msg == "" {
		msg = e.Title
	}
	if msg == "" {
		msg = strings.TrimSpace(string(e.Body))
	}
	return fmt.Sprintf("%d: %s", e.Status, msg)
}

// do sends one request to /api/v1 and decodes a 2xx answer into out.
func (c *cmd) do(method, path string, q url.Values, body, out any) error {
	_, raw, err := c.raw(method, path, q, body, c.Getenv("HAGANE_TOKEN"))
	if err != nil {
		return err
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func (c *cmd) raw(method, path string, q url.Values, body any, token string) (int, []byte, error) {
	base, err := c.base()
	if err != nil {
		return 0, nil, err
	}
	if token == "" {
		return 0, nil, errors.New("no token: set HAGANE_TOKEN, or run 'hags auth login'")
	}
	hc, err := c.http()
	if err != nil {
		return 0, nil, err
	}
	u := base + "/api/v1" + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	var rd io.Reader
	ctype := "application/json"
	switch b := body.(type) {
	case nil:
	case []byte:
		rd = bytes.NewReader(b)
	case fileBody:
		// A file's bytes, as long as they take: no timeout but the call's.
		rd, ctype, hc.Timeout = b, "application/octet-stream", 0
	default:
		j, err := json.Marshal(b)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(c.ctx, method, u, rd)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+client.Bearer(c.ctx, token))
	req.Header.Set("Accept", "application/json")
	if rd != nil {
		req.Header.Set("Content-Type", ctype)
	}
	if f, ok := body.(fileBody); ok {
		req.ContentLength = f.size
	}
	if c.ua != "" {
		req.Header.Set("User-Agent", c.ua)
	}
	for k, vs := range c.header {
		req.Header[k] = vs
	}
	resp, err := hc.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	if resp.StatusCode/100 != 2 {
		e := &APIError{Status: resp.StatusCode, Body: raw}
		var p struct{ Title, Detail string }
		if json.Unmarshal(raw, &p) == nil {
			e.Title, e.Detail = p.Title, p.Detail
		}
		return resp.StatusCode, raw, e
	}
	return resp.StatusCode, raw, nil
}

// fileBody is a request body sent as it is, not as JSON: a file's bytes.
type fileBody struct {
	io.Reader
	size int64
}

// repoPath is /repos/owner/name for --repo, HAGANE_REPO or the remote.
func (c *cmd) repoPath() (string, error) {
	if c.owner == "" {
		full := c.repo
		if full == "" {
			full = c.Getenv("HAGANE_REPO")
		}
		var err error
		if full != "" {
			c.owner, c.name, err = client.ParseFullName(full)
		} else {
			var base string
			if base, err = c.base(); err != nil {
				return "", err
			}
			var r *client.Repo
			if r, err = client.OpenRepo(c.Dir); err == nil {
				c.owner, c.name, err = r.RemoteRepo(base)
			}
		}
		if err != nil {
			return "", fmt.Errorf("which repository? %w (or give --repo OWNER/REPO)", err)
		}
	}
	return "/repos/" + url.PathEscape(c.owner) + "/" + url.PathEscape(c.name), nil
}

func (c *cmd) page(kind string, n int64) string {
	base, _ := c.base()
	return fmt.Sprintf("%s/%s/%s/%s/%d", base, c.owner, c.name, kind, n)
}

func (c *cmd) printJSON(v any) error {
	enc := json.NewEncoder(c.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (c *cmd) table() *tabwriter.Writer { return tabwriter.NewWriter(c.Stdout, 0, 4, 2, ' ', 0) }

func day(t time.Time) string { return t.UTC().Format("2006-01-02") }

func labels(ls []hagane.Label) string {
	names := make([]string, 0, len(ls))
	for _, l := range ls {
		names = append(names, l.Name)
	}
	return strings.Join(names, ", ")
}

// --- issues ------------------------------------------------------------

func (c *cmd) issueList(args []string) error {
	fs := c.flags("issue list", true, true)
	state := fs.String("state", "open", "open, closed or all")
	label := fs.String("label", "", "labels, comma-separated, all of which an issue has")
	assignee := fs.String("assignee", "", "an assignee's login")
	author := fs.String("author", "", "an author's login")
	limit := fs.Int("limit", 30, "at most this many (1-100)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	q := url.Values{"state": {*state}, "limit": {strconv.Itoa(min(max(*limit, 1), 100))}}
	for k, v := range map[string]string{"labels": *label, "assignee": *assignee, "author": *author} {
		if v != "" {
			q.Set(k, v)
		}
	}
	var page hagane.IssuePage
	if err := c.do(http.MethodGet, rp+"/issues", q, nil, &page); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No issues.")
		return nil
	}
	tw := c.table()
	for _, i := range page.Items {
		fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%s\n", i.Number, i.State, i.Title, labels(i.Labels), day(i.UpdatedAt))
	}
	return tw.Flush()
}

func (c *cmd) issueView(args []string) error {
	fs := c.flags("issue view", true, true)
	comments := fs.Bool("comments", false, "show the comments too")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, err := number(pos, "issue")
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var i hagane.Issue
	if err := c.do(http.MethodGet, fmt.Sprintf("%s/issues/%d", rp, n), nil, nil, &i); err != nil {
		return err
	}
	var cs hagane.IssueCommentPage
	if *comments {
		if err := c.do(http.MethodGet, fmt.Sprintf("%s/issues/%d/comments", rp, n), url.Values{"limit": {"100"}}, nil, &cs); err != nil {
			return err
		}
	}
	if c.json {
		if *comments {
			return c.printJSON(map[string]any{"issue": i, "comments": cs.Items})
		}
		return c.printJSON(i)
	}
	fmt.Fprintf(c.Stdout, "%s #%d\n%s · opened by %s on %s · %d comments\n", i.Title, i.Number, i.State, i.Author.Login, day(i.CreatedAt), i.Comments)
	if l := labels(i.Labels); l != "" {
		fmt.Fprintln(c.Stdout, "Labels:", l)
	}
	if body := strings.TrimSpace(i.Body); body != "" {
		fmt.Fprintf(c.Stdout, "\n%s\n", body)
	}
	for _, cm := range cs.Items {
		fmt.Fprintf(c.Stdout, "\n— %s on %s\n%s\n", cm.Author.Login, day(cm.CreatedAt), strings.TrimSpace(cm.Body))
	}
	fmt.Fprintf(c.Stdout, "\n%s\n", c.page("issues", i.Number))
	return nil
}

func (c *cmd) issueCreate(args []string) error {
	fs := c.flags("issue create", true, false)
	title := fs.String("title", "", "the title")
	body := fs.String("body", "", "the body (- for stdin)")
	bodyFile := fs.String("body-file", "", "read the body from a file (- for stdin)")
	var ls, as multi
	fs.Var(&ls, "label", "a label (again for more)")
	fs.Var(&as, "assignee", "an assignee's login (again for more)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*title) == "" {
		return errors.New("--title is required")
	}
	b, err := c.text(*body, *bodyFile)
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	in := hagane.CreateIssue{Title: *title, Body: b}
	if len(ls) > 0 {
		in.Labels = (*[]string)(&ls)
	}
	if len(as) > 0 {
		in.Assignees = (*[]string)(&as)
	}
	var i hagane.Issue
	if err := c.do(http.MethodPost, rp+"/issues", nil, in, &i); err != nil {
		return err
	}
	fmt.Fprintln(c.Stdout, c.page("issues", i.Number))
	return nil
}

func (c *cmd) issueState(args []string, to hagane.IssueState) error {
	verb := "close"
	if to == hagane.Open {
		verb = "reopen"
	}
	fs := c.flags("issue "+verb, true, false)
	reason := ""
	if verb == "close" {
		fs.StringVar(&reason, "reason", "", "completed or not_planned")
	}
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, err := number(pos, "issue")
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	in := hagane.UpdateIssue{State: &to}
	if reason != "" {
		r := hagane.UpdateIssueStateReason(reason)
		in.StateReason = &r
	}
	var i hagane.Issue
	if err := c.do(http.MethodPatch, fmt.Sprintf("%s/issues/%d", rp, n), nil, in, &i); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "#%d is %s.\n", i.Number, i.State)
	return nil
}

func (c *cmd) issueComment(args []string) error {
	fs := c.flags("issue comment", true, false)
	body := fs.String("body", "", "the comment (- for stdin)")
	bodyFile := fs.String("body-file", "", "read the comment from a file (- for stdin)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, err := number(pos, "issue")
	if err != nil {
		return err
	}
	b, err := c.text(*body, *bodyFile)
	if err != nil {
		return err
	}
	if b == nil || strings.TrimSpace(*b) == "" {
		return errors.New("--body or --body-file is required")
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var cm hagane.IssueComment
	if err := c.do(http.MethodPost, fmt.Sprintf("%s/issues/%d/comments", rp, n), nil, hagane.IssueCommentBody{Body: *b}, &cm); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "%s#comment-%s\n", c.page("issues", n), cm.Id)
	return nil
}

// --- pull requests -----------------------------------------------------

func pullState(p hagane.Pull) string {
	switch {
	case p.Merged:
		return "merged"
	case p.Draft && p.Issue.State == hagane.Open:
		return "draft"
	}
	return string(p.Issue.State)
}

func (c *cmd) prList(args []string) error {
	fs := c.flags("pr list", true, true)
	state := fs.String("state", "open", "open, closed, merged or all")
	head := fs.String("head", "", "the head branch")
	base := fs.String("base", "", "the base branch")
	limit := fs.Int("limit", 30, "at most this many (1-100)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	q := url.Values{"state": {*state}, "limit": {strconv.Itoa(min(max(*limit, 1), 100))}}
	for k, v := range map[string]string{"head": *head, "base": *base} {
		if v != "" {
			q.Set(k, v)
		}
	}
	var page hagane.PullPage
	if err := c.do(http.MethodGet, rp+"/pulls", q, nil, &page); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No pull requests.")
		return nil
	}
	tw := c.table()
	for _, p := range page.Items {
		fmt.Fprintf(tw, "#%d\t%s\t%s\t%s → %s\t%s\n", p.Number, pullState(p), p.Issue.Title, p.Head.Ref, p.Base.Ref, day(p.Issue.UpdatedAt))
	}
	return tw.Flush()
}

// pull parses a pull request command's flags and fetches the one it
// names, or the current branch's open one when it names none (as gh
// does), returning it and its API path. asJSON gives it --json.
func (c *cmd) pull(args []string, name string, asJSON bool, extra func(*flag.FlagSet)) (hagane.Pull, string, error) {
	fs := c.flags(name, true, asJSON)
	if extra != nil {
		extra(fs)
	}
	pos, err := parse(fs, args)
	if err != nil {
		return hagane.Pull{}, "", err
	}
	rp, err := c.repoPath()
	if err != nil {
		return hagane.Pull{}, "", err
	}
	var n int64
	if len(pos) == 0 && name != "pr checkout" {
		if n, err = c.branchPull(rp); err != nil {
			return hagane.Pull{}, "", err
		}
	} else if n, err = number(pullRef(pos), "pull request"); err != nil {
		return hagane.Pull{}, "", err
	}
	var p hagane.Pull
	err = c.do(http.MethodGet, fmt.Sprintf("%s/pulls/%d", rp, n), nil, nil, &p)
	return p, fmt.Sprintf("%s/pulls/%d", rp, n), err
}

func (c *cmd) prView(args []string) error {
	p, _, err := c.pull(args, "pr view", true, nil)
	if err != nil {
		return err
	}
	if c.json {
		return c.printJSON(p)
	}
	fmt.Fprintf(c.Stdout, "%s #%d\n%s · %s wants to merge %d commits into %s from %s · +%d −%d in %d files\n", p.Issue.Title, p.Number, pullState(p),
		p.Issue.Author.Login, p.Commits, p.Base.Ref, p.Head.Ref, p.Additions, p.Deletions, p.ChangedFiles)
	if p.ReviewDecision != "" {
		fmt.Fprintln(c.Stdout, "Review:", p.ReviewDecision)
	}
	if p.MergeBlockers != nil {
		for _, b := range *p.MergeBlockers {
			fmt.Fprintln(c.Stdout, "Blocked:", b.Message)
		}
	}
	if body := strings.TrimSpace(p.Issue.Body); body != "" {
		fmt.Fprintf(c.Stdout, "\n%s\n", body)
	}
	fmt.Fprintf(c.Stdout, "\n%s\n", c.page("pulls", p.Number))
	return nil
}

// git runs git in the call's directory.
func (c *cmd) git(args ...string) (string, error) {
	cmd := exec.CommandContext(c.ctx, "git", args...) // #nosec G204 -- git, with the user's own arguments and no shell
	cmd.Dir = c.Dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %s", args[0], strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func (c *cmd) prCreate(args []string) error {
	fs := c.flags("pr create", true, false)
	title := fs.String("title", "", "the title")
	body := fs.String("body", "", "the description (- for stdin)")
	bodyFile := fs.String("body-file", "", "read the description from a file (- for stdin)")
	head := fs.String("head", "", "the branch to merge (default: the current branch)")
	base := fs.String("base", "", "the branch to merge into (default: the repository's default)")
	draft := fs.Bool("draft", false, "open it as a draft")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*title) == "" {
		return errors.New("--title is required")
	}
	b, err := c.text(*body, *bodyFile)
	if err != nil {
		return err
	}
	if *head == "" {
		if *head, err = c.git("symbolic-ref", "--quiet", "--short", "HEAD"); err != nil {
			return errors.New("no current branch: give --head")
		}
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	if *base == "" {
		var r hagane.Repository
		if err := c.do(http.MethodGet, rp, nil, nil, &r); err != nil {
			return err
		}
		*base = r.DefaultBranch
	}
	var p hagane.Pull
	if err := c.do(http.MethodPost, rp+"/pulls", nil, hagane.CreatePull{Title: *title, Body: b, Head: *head, Base: *base, Draft: draft}, &p); err != nil {
		return err
	}
	fmt.Fprintln(c.Stdout, c.page("pulls", p.Number))
	return nil
}

func (c *cmd) prMerge(args []string) error {
	var method, approval string
	var del bool
	p, path, err := c.pull(args, "pr merge", false, func(fs *flag.FlagSet) {
		fs.StringVar(&method, "method", "", "merge, squash, rebase or fast_forward (default: the repository's)")
		fs.BoolVar(&del, "delete-branch", false, "delete the head branch after")
		fs.StringVar(&approval, "approval", "", "an agent's: the approval a person gave its merge")
	})
	if err != nil {
		return err
	}
	if approval != "" {
		c.header = http.Header{"Approval-Id": {approval}}
	}
	in := hagane.MergePull{Sha: &p.Head.Sha}
	if method != "" {
		m := hagane.MergeMethod(method)
		in.Method = &m
	}
	if del {
		in.DeleteBranch = &del
	}
	status, raw, err := c.raw(http.MethodPut, path+"/merge", nil, in, c.Getenv("HAGANE_TOKEN"))
	if err != nil {
		return err
	}
	if status == http.StatusAccepted { // an agent's merge, waiting for its human
		var ap struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &ap)
		fmt.Fprintf(c.Stdout, "Merging #%d waits for a person's approval (%[2]s); once it's given, run this again with --approval %[2]s.\n", p.Number, ap.ID)
		return nil
	}
	fmt.Fprintf(c.Stdout, "Merged #%d into %s.\n", p.Number, p.Base.Ref)
	return nil
}

func (c *cmd) prCheckout(args []string) error {
	remote := "origin"
	p, _, err := c.pull(args, "pr checkout", false, func(fs *flag.FlagSet) {
		fs.StringVar(&remote, "remote", "origin", "the git remote to fetch from")
	})
	if err != nil {
		return err
	}
	if p.Head.CrossRepo != nil && *p.Head.CrossRepo {
		return errors.New("its branch is in another repository; check it out from there")
	}
	ref := p.Head.Ref
	if _, err := c.git("fetch", remote, "refs/heads/"+ref+":refs/remotes/"+remote+"/"+ref); err != nil {
		return err
	}
	if _, err := c.git("rev-parse", "--verify", "--quiet", "refs/heads/"+ref); err == nil {
		if _, err := c.git("switch", ref); err != nil {
			return err
		}
		fmt.Fprintf(c.Stdout, "On %s; 'git merge --ff-only %s/%s' brings it up to date.\n", ref, remote, ref)
		return nil
	}
	if _, err := c.git("switch", "-c", ref, "--track", remote+"/"+ref); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "On %s, tracking %s/%s.\n", ref, remote, ref)
	return nil
}

// --- runs --------------------------------------------------------------

func (c *cmd) runList(args []string) error {
	fs := c.flags("run list", true, true)
	branch := fs.String("branch", "", "runs on this branch")
	status := fs.String("status", "", "queued, running, success, failure, cancelled, ...")
	workflow := fs.String("workflow", "", "a workflow's file name")
	limit := fs.Int("limit", 20, "at most this many (1-100)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(min(max(*limit, 1), 100))}}
	for k, v := range map[string]string{"branch": *branch, "status": *status, "workflow": *workflow} {
		if v != "" {
			q.Set(k, v)
		}
	}
	var page hagane.WorkflowRunPage
	if err := c.do(http.MethodGet, rp+"/actions/runs", q, nil, &page); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No runs.")
		return nil
	}
	tw := c.table()
	for _, r := range page.Items {
		fmt.Fprintf(tw, "#%d\t%s\t%s\t%s\t%s\t%s\n", r.Number, r.Status, r.Name, strings.TrimPrefix(r.Ref, "refs/heads/"), r.Event, day(r.CreatedAt))
	}
	return tw.Flush()
}

func (c *cmd) runView(args []string) error {
	fs := c.flags("run view", true, true)
	log := fs.Bool("log", false, "print its jobs' logs")
	logFailed := fs.Bool("log-failed", false, "print its failed jobs' logs")
	job := fs.Int64("job", 0, "with --log, only this job's (its id, from --json)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, err := number(pos, "run")
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var r hagane.WorkflowRun
	if err := c.do(http.MethodGet, fmt.Sprintf("%s/actions/runs/%d", rp, n), nil, nil, &r); err != nil {
		return err
	}
	var jobs hagane.WorkflowJobPage
	if err := c.do(http.MethodGet, fmt.Sprintf("%s/actions/runs/%d/jobs", rp, n), nil, nil, &jobs); err != nil {
		return err
	}
	if *log || *logFailed {
		if err := c.jobLogs(rp, jobs.Items, *job, *logFailed); err != nil {
			return err
		}
	} else if c.json {
		return c.printJSON(map[string]any{"run": r, "jobs": jobs.Items})
	} else {
		c.printRun(r, jobs.Items)
	}
	if r.Status == hagane.RunFailure {
		return exitError(1)
	}
	return nil
}

func (c *cmd) printRun(r hagane.WorkflowRun, jobs []hagane.WorkflowJob) {
	fmt.Fprintf(c.Stdout, "%s #%d\n%s · %s on %s at %.7s · attempt %d\n", r.Name, r.Number, r.Status, r.Event, strings.TrimPrefix(r.Ref, "refs/heads/"), r.Sha, r.Attempt)
	if r.Error != nil && *r.Error != "" {
		fmt.Fprintln(c.Stdout, "Error:", *r.Error)
	}
	tw := c.table()
	for _, j := range jobs {
		fmt.Fprintf(tw, "  %s\t%s\t%d\n", j.Name, j.Status, j.Id)
	}
	_ = tw.Flush()
	fmt.Fprintf(c.Stdout, "\n%s\n", c.page("actions/runs", r.Number))
}

// --- releases ----------------------------------------------------------

func (c *cmd) releaseList(args []string) error {
	fs := c.flags("release list", true, true)
	limit := fs.Int("limit", 30, "at most this many (1-100)")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var page hagane.ReleasePage
	if err := c.do(http.MethodGet, rp+"/releases", url.Values{"limit": {strconv.Itoa(min(max(*limit, 1), 100))}}, nil, &page); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(page.Items)
	}
	if len(page.Items) == 0 {
		fmt.Fprintln(c.Stderr, "No releases.")
		return nil
	}
	tw := c.table()
	for _, r := range page.Items {
		kind := ""
		switch {
		case r.Draft:
			kind = "draft"
		case r.Latest:
			kind = "latest"
		case r.Prerelease:
			kind = "pre-release"
		}
		when := r.CreatedAt
		if r.PublishedAt != nil {
			when = *r.PublishedAt
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", r.Tag, r.Title, kind, day(when))
	}
	return tw.Flush()
}

func (c *cmd) releaseView(args []string) error {
	fs := c.flags("release view", true, true)
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("give one tag")
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var r hagane.Release
	if err := c.do(http.MethodGet, rp+"/tags/"+url.PathEscape(pos[0])+"/release", nil, nil, &r); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(r)
	}
	fmt.Fprintf(c.Stdout, "%s (%s)\nby %s on %s\n", r.Title, r.Tag, r.Author.Login, day(r.CreatedAt))
	if body := strings.TrimSpace(r.Body); body != "" {
		fmt.Fprintf(c.Stdout, "\n%s\n", body)
	}
	for _, a := range r.Assets {
		fmt.Fprintf(c.Stdout, "  %s\t%d bytes\n", a.Name, a.Size)
	}
	base, _ := c.base()
	fmt.Fprintf(c.Stdout, "\n%s/%s/%s/releases/tag/%s\n", base, c.owner, c.name, url.PathEscape(r.Tag))
	return nil
}

func (c *cmd) releaseCreate(args []string) error {
	fs := c.flags("release create", true, false)
	title := fs.String("title", "", "the title (default: the tag, or the generated notes')")
	notes := fs.String("notes", "", "the notes (- for stdin)")
	notesFile := fs.String("notes-file", "", "read the notes from a file (- for stdin)")
	generate := fs.Bool("generate-notes", false, "write the notes from the pull requests merged since the release before (after --notes' own)")
	since := fs.String("notes-start-tag", "", "with --generate-notes, the tag to start after")
	target := fs.String("target", "", "the branch or commit to tag, when the tag doesn't exist yet")
	draft := fs.Bool("draft", false, "keep it a draft")
	pre := fs.Bool("prerelease", false, "mark it a pre-release")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) < 1 {
		return errors.New("give a tag, and any files to attach")
	}
	tag, files := pos[0], pos[1:]
	for _, f := range files { // before anything is made
		if _, err := os.Stat(c.path(f)); err != nil {
			return err
		}
	}
	b, err := c.text(*notes, *notesFile)
	if err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	if *generate {
		q := url.Values{"tag": {tag}}
		if *target != "" {
			q.Set("target", *target)
		}
		if *since != "" {
			q.Set("since", *since)
		}
		var gen hagane.ReleaseNotes
		if err := c.do(http.MethodGet, rp+"/releases/notes", q, nil, &gen); err != nil {
			return err
		}
		body := gen.Body
		if b != nil && strings.TrimSpace(*b) != "" {
			body = strings.TrimRight(*b, "\n") + "\n\n" + gen.Body
		}
		b = &body
		if *title == "" && gen.Title != "" {
			*title = gen.Title
		}
	}
	// With files, it's made a draft, they're added, and then it's
	// published: no one sees it without them.
	asDraft := *draft || len(files) > 0
	in := hagane.CreateRelease{Tag: tag, Body: b, Draft: &asDraft, Prerelease: pre}
	if *title != "" {
		in.Title = title
	}
	if *target != "" {
		in.Target = target
	}
	var r hagane.Release
	if err := c.do(http.MethodPost, rp+"/releases", nil, in, &r); err != nil {
		return err
	}
	for _, f := range files {
		if _, err := c.uploadAsset(rp, r, f, false); err != nil {
			return fmt.Errorf("%w (the release %s is left a draft)", err, r.Tag)
		}
	}
	if asDraft && !*draft {
		no := false
		if err := c.do(http.MethodPatch, rp+"/releases/"+r.Id.String(), nil, hagane.UpdateRelease{Draft: &no}, &r); err != nil {
			return fmt.Errorf("publishing it: %w (the release %s is left a draft)", err, r.Tag)
		}
	}
	base, _ := c.base()
	fmt.Fprintf(c.Stdout, "%s/%s/%s/releases/tag/%s\n", base, c.owner, c.name, url.PathEscape(r.Tag))
	return nil
}

// --- repo, api, auth -----------------------------------------------------

func (c *cmd) repoView(args []string) error {
	fs := c.flags("repo view", true, true)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	rp, err := c.repoPath()
	if err != nil {
		return err
	}
	var r hagane.Repository
	if err := c.do(http.MethodGet, rp, nil, nil, &r); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(r)
	}
	fmt.Fprintf(c.Stdout, "%s (%s)\n", r.FullName, r.Visibility)
	if r.Description != nil && *r.Description != "" {
		fmt.Fprintln(c.Stdout, *r.Description)
	}
	fmt.Fprintln(c.Stdout, "Default branch:", r.DefaultBranch)
	if r.CloneUrl != nil {
		fmt.Fprintln(c.Stdout, "Clone:", *r.CloneUrl)
	}
	return nil
}

// api sends one request as the user and prints the answer, as 'gh api'.
func (c *cmd) api(args []string) error {
	fs := c.flags("api", false, false)
	method := fs.String("X", "", "the method (default GET, or POST with fields or input)")
	var fields, raw multi
	fs.Var(&fields, "f", "key=value: a string field (a query parameter for GET)")
	fs.Var(&raw, "F", "key=value: a JSON field, such as n=3 or ok=true")
	input := fs.String("input", "", "the request body, from a file (- for stdin)")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errors.New("give one path, such as /user or /repos/{owner}/{repo}/issues")
	}
	path := "/" + strings.TrimPrefix(strings.TrimPrefix(pos[0], "/"), "api/v1/")
	if strings.Contains(path, "{owner}") || strings.Contains(path, "{repo}") {
		if _, err := c.repoPath(); err != nil {
			return err
		}
		path = strings.NewReplacer("{owner}", url.PathEscape(c.owner), "{repo}", url.PathEscape(c.name)).Replace(path)
	}
	m := strings.ToUpper(*method)
	if m == "" {
		m = http.MethodGet
		if len(fields)+len(raw) > 0 || *input != "" {
			m = http.MethodPost
		}
	}
	var q url.Values
	var body any
	if p, query, ok := strings.Cut(path, "?"); ok {
		path = p
		if q, err = url.ParseQuery(query); err != nil {
			return err
		}
	}
	switch {
	case *input != "":
		b, err := c.text("", *input)
		if err != nil {
			return err
		}
		body = []byte(*b)
	case m == http.MethodGet || m == http.MethodDelete && len(raw) == 0:
		if q == nil {
			q = url.Values{}
		}
		for _, f := range fields {
			k, v, _ := strings.Cut(f, "=")
			q.Add(k, v)
		}
	default:
		obj := map[string]any{}
		for _, f := range fields {
			k, v, _ := strings.Cut(f, "=")
			obj[k] = v
		}
		for _, f := range raw {
			k, v, _ := strings.Cut(f, "=")
			var j any
			if err := json.Unmarshal([]byte(v), &j); err != nil {
				j = v
			}
			obj[k] = j
		}
		if len(obj) > 0 {
			body = obj
		}
	}
	_, out, err := c.raw(m, path, q, body, c.Getenv("HAGANE_TOKEN"))
	var ae *APIError
	if err != nil && !errors.As(err, &ae) {
		return err
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, out, "", "  ") == nil {
		pretty.WriteByte('\n')
		out = pretty.Bytes()
	}
	_, _ = c.Stdout.Write(out)
	if ae != nil {
		fmt.Fprintf(c.Stderr, "hags: %d\n", ae.Status)
		return exitError(1)
	}
	return nil
}

func (c *cmd) authLogin(args []string) error {
	fs := c.flags("auth login", false, false)
	u := fs.String("url", c.Getenv("HAGANE_URL"), "Hagane's URL")
	scopes := fs.String("scopes", "", "in a browser: the scopes to ask for, comma-separated (default: everything you may)")
	noBrowser := fs.Bool("no-browser", false, "in a browser: print the page's address, and don't open it")
	if _, err := parse(fs, args); err != nil {
		return err
	}
	base := strings.TrimRight(strings.TrimSpace(*u), "/")
	if pu, err := url.Parse(base); err != nil || pu.Host == "" || pu.Scheme != "https" && pu.Scheme != "http" {
		return errors.New("give Hagane's URL: hags auth login --url https://hagane.example")
	}
	if c.SetDefaults == nil {
		return errors.New("signing in keeps the token in hagsd's config file, and no daemon is running (is HAGS_DAEMON off?)")
	}
	prev := c.Getenv
	c.Getenv = func(k string) string {
		if k == "HAGANE_URL" {
			return base
		}
		return prev(k)
	}
	keep := map[string]string{"HAGANE_URL": base}
	token := strings.TrimSpace(string(c.Stdin))
	if token != "" {
		// A pasted token: it renews nothing.
		keep["HAGANE_TOKEN"] = token
		keep[client.RefreshTokenVar], keep[client.TokenExpiresVar], keep[client.DeviceIDVar] = "", "", ""
	} else {
		t, err := c.deviceLogin(base, *scopes, !*noBrowser)
		if err != nil {
			return err
		}
		token = t.AccessToken
		for k, v := range t.Env(time.Now()) {
			keep[k] = v
		}
	}
	var me hagane.AuthenticatedUser
	if _, raw, err := c.raw(http.MethodGet, "/user", nil, nil, token); err != nil {
		return fmt.Errorf("that token didn't sign in to %s: %w", base, err)
	} else if err := json.Unmarshal(raw, &me); err != nil {
		return err
	}
	if err := c.SetDefaults(keep); err != nil {
		return err
	}
	fmt.Fprintf(c.Stdout, "Signed in to %s as %s.\n", base, me.Login)
	return nil
}

// deviceLogin signs in in a browser (RFC 8628): it shows a code, opens
// the page to type it in, and waits for the person to approve it.
func (c *cmd) deviceLogin(base, scopes string, browser bool) (client.Token, error) {
	hc, err := c.http()
	if err != nil {
		return client.Token{}, err
	}
	host, _ := os.Hostname()
	form := url.Values{"device_name": {host}}
	if scopes != "" {
		form.Set("scope", strings.Join(strings.FieldsFunc(scopes, func(r rune) bool { return r == ',' || r == ' ' }), " "))
	}
	var dc struct {
		DeviceCode      string `json:"device_code"`
		UserCode        string `json:"user_code"`
		VerificationURI string `json:"verification_uri"`
		Complete        string `json:"verification_uri_complete"`
		ExpiresIn       int    `json:"expires_in"`
		Interval        int    `json:"interval"`
	}
	if err := client.PostForm(c.ctx, hc, base, "/oauth/device/code", c.ua, form, &dc); err != nil {
		return client.Token{}, fmt.Errorf("%s didn't start a sign-in: %w", base, err)
	}
	fmt.Fprintf(c.Stdout, "Your one-time code: %s\nApprove it at %s\n", dc.UserCode, dc.VerificationURI)
	if browser && openBrowser(c.ctx, dc.Complete) == nil {
		fmt.Fprintln(c.Stdout, "(Opened it in your browser. Check that the page shows the same code.)")
	}
	fmt.Fprintln(c.Stdout, "Waiting for you to approve it...")
	wait := time.Duration(max(dc.Interval, 1)) * time.Second
	deadline := time.Now().Add(time.Duration(dc.ExpiresIn) * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-c.ctx.Done():
			return client.Token{}, c.ctx.Err()
		case <-time.After(wait):
		}
		t, err := client.RequestToken(c.ctx, hc, base, c.ua, url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {dc.DeviceCode}})
		var oe *client.OAuthError
		switch {
		case err == nil:
			return t, nil
		case errors.As(err, &oe) && oe.Code == "authorization_pending":
		case errors.As(err, &oe) && oe.Code == "slow_down":
			wait += 5 * time.Second
		case errors.As(err, &oe) && oe.Code == "access_denied":
			return client.Token{}, errors.New("the sign-in was refused in the browser")
		default:
			return client.Token{}, err
		}
	}
	return client.Token{}, errors.New("the code expired before it was approved: run 'hags auth login' again")
}

// openBrowser opens u in this user's browser.
func openBrowser(ctx context.Context, u string) error {
	name := "xdg-open"
	if runtime.GOOS == "darwin" {
		name = "open"
	}
	return exec.CommandContext(ctx, name, u).Run() // #nosec G204 -- Hagane's own page, on its own URL, opened with open or xdg-open
}

func (c *cmd) authStatus(args []string) error {
	fs := c.flags("auth status", false, true)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	base, err := c.base()
	if err != nil {
		return err
	}
	var me hagane.AuthenticatedUser
	if err := c.do(http.MethodGet, "/user", nil, nil, &me); err != nil {
		return err
	}
	if c.json {
		return c.printJSON(me)
	}
	fmt.Fprintf(c.Stdout, "%s as %s (%s, %s).\n", base, me.Login, me.Kind, me.Enterprise)
	if c.Getenv(client.DeviceIDVar) != "" && c.Getenv(client.RefreshTokenVar) != "" {
		fmt.Fprintln(c.Stdout, "Signed in in a browser: this device renews its own token. 'hags auth logout' signs it out.")
	}
	return nil
}

func (c *cmd) authLogout(args []string) error {
	fs := c.flags("auth logout", false, false)
	if _, err := parse(fs, args); err != nil {
		return err
	}
	if c.SetDefaults == nil {
		return errors.New("no daemon is running, so there is no kept token")
	}
	// A device signed in in a browser is signed out at Hagane too.
	if dev := c.Getenv(client.DeviceIDVar); dev != "" {
		if _, _, err := c.raw(http.MethodDelete, "/user/devices/"+url.PathEscape(dev), nil, nil, c.Getenv("HAGANE_TOKEN")); err != nil {
			fmt.Fprintln(c.Stderr, "hags: Hagane didn't sign this device out (revoke it in your settings):", err)
		}
	}
	if err := c.SetDefaults(map[string]string{"HAGANE_TOKEN": "", client.RefreshTokenVar: "", client.TokenExpiresVar: "",
		client.DeviceIDVar: ""}); err != nil {
		return err
	}
	fmt.Fprintln(c.Stdout, "Signed out: the daemon keeps no token now. HAGANE_TOKEN, if set, still applies.")
	return nil
}
