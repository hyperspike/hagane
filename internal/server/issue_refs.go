package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/markup"
	mdrefs "github.com/hyperspike/hagane/internal/refs"
	"github.com/hyperspike/hagane/internal/store/db"
)

// References and closing keywords (00102, docs/design/collaboration.md §2).

// refPart is what in an issue or a pull request a text is: a comment, a
// review or a line comment, or, when empty, its description.
type refPart struct{ comment, review, line *uuid.UUID }

// setRefs records what a text of an issue's refers to, as it is written or
// edited; for a pending review's, as it is submitted.
func (s *Server) setRefs(ctx context.Context, issue uuid.UUID, part refPart, body string) error {
	if err := s.setAttachments(ctx, issue, part, body); err != nil {
		return err
	}
	arg := db.SetIssueRefsParams{Source: issue, Comment: part.comment, Review: part.review, Line: part.line, Owners: []string{}, Names: []string{}, Numbers: []int64{},
		Closing: []bool{}, At: s.now()}
	for _, r := range mdrefs.Markdown(body, s.baseURL).Refs {
		arg.Owners, arg.Names = append(arg.Owners, r.Owner), append(arg.Names, r.Repo)
		arg.Numbers, arg.Closing = append(arg.Numbers, r.Number), append(arg.Closing, r.Closes)
	}
	if err := q(ctx).SetIssueRefs(ctx, arg); err != nil {
		return internalError(err)
	}
	return nil
}

// setReviewRefs records what a review just submitted, and its line
// comments, refer to.
func (s *Server) setReviewRefs(ctx context.Context, r db.PullReview) error {
	if err := s.setRefs(ctx, r.IssueID, refPart{review: &r.ID}, r.Body); err != nil {
		return err
	}
	cs, err := q(ctx).ReviewCommentBodies(ctx, r.ID)
	if err != nil {
		return internalError(err)
	}
	for _, c := range cs {
		if err := s.setRefs(ctx, r.IssueID, refPart{line: &c.ID}, c.Body); err != nil {
			return err
		}
	}
	return nil
}

// closingLinks are the issues a pull request closes when it merges, or the
// open pull requests that would close an issue, that the caller can read.
func closingLinks(ctx context.Context, id uuid.UUID) ([]api.IssueLink, error) {
	rows, err := q(ctx).ClosingLinks(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	out := make([]api.IssueLink, len(rows))
	for i, r := range rows {
		out[i] = api.IssueLink{Repository: r.Repository, Number: r.Number, Title: r.Title, State: api.IssueState(r.State)}
	}
	return out, nil
}

// maxClosingCommits bounds the commits read for closing keywords: a merge
// or a push of more closes what its newest ones name.
const maxClosingCommits = 250

// commitsClose are the numbers of the repo's own issues that messages, and
// the messages of the commits head has and base doesn't, close. A commit
// closes no other repo's issue: whoever merges a pull request sees what
// its description closes, but not what each of its commits says.
func (s *Server) commitsClose(ctx context.Context, r *repoRow, base, head string, messages ...string) ([]int64, error) {
	ctx = AsService(ctx)
	view, _, err := s.git.CompareView(ctx, r.key(), base, head, false, false)
	if err != nil {
		return nil, err
	}
	cs := view.Commits
	if len(cs) > maxClosingCommits {
		cs = cs[:maxClosingCommits]
	}
	ids := make([]string, len(cs))
	for i, c := range cs {
		ids[i] = c.Id
	}
	more, err := s.git.CommitMessages(ctx, r.key(), ids)
	if err != nil {
		return nil, err
	}
	old, more, err := s.oldCommitsClose(ctx, r, cs, more)
	if err != nil {
		return nil, err
	}
	out := append([]int64{}, old...)
	for _, m := range append(messages, more...) {
		for _, f := range mdrefs.Text(m, s.baseURL).Refs {
			if f.Closes && (f.Owner == "" || (strings.EqualFold(f.Owner, r.Owner) && strings.EqualFold(f.Repo, r.Name))) {
				out = append(out, f.Number)
			}
		}
	}
	return out, nil
}

// oldCommitsClose is commitsClose for the commits of a repo from GitLab
// that were written before it came: they name issues by the numbers those
// had there (docs/design/importers.md §4), so another's would be closed.
// It gives the messages that are left. A commit goes by its author's date,
// which a rebase keeps; to fake it gains nothing, as an issue is closed
// only for those who may close it.
func (s *Server) oldCommitsClose(ctx context.Context, r *repoRow, cs []api.GitCommit, messages []string) (numbers []int64, rest []string, err error) {
	id, err := uuid.Parse(r.ID)
	if err != nil {
		return nil, nil, err
	}
	qs := s.store.Queries()
	from, err := qs.ImportedFrom(ctx, id)
	if err != nil || len(from) == 0 {
		return nil, messages, err
	}
	if len(messages) != len(cs) { // whose is whose?
		return nil, nil, errors.New("git gave other commits than were asked for")
	}
	at := gitlab.Place{Web: from[0].Host, Project: from[0].Source}
	iids := []int64{}
	for i, m := range messages {
		if !cs[i].Author.Date.Before(from[0].FinishedAt) {
			rest = append(rest, m)
			continue
		}
		for _, n := range gitlab.MessageNames(m, at) {
			if n.Closes && strings.EqualFold(n.Project, at.Project) {
				iids = append(iids, n.IID)
			}
		}
	}
	rows, err := qs.ImportedNumbers(ctx, db.ImportedNumbersParams{RepoID: id, Iids: iids})
	for _, n := range rows {
		numbers = append(numbers, n.Number)
	}
	return numbers, rest, err
}

// closeMerged closes, as the caller, the issues that pull request i, just
// merged into p's base, closes: those its description names, and those of
// numbers, which its commits did. The merge is in git for good, so a
// failure here is logged and undone alone.
func (s *Server) closeMerged(ctx context.Context, sc scope, i db.Issue, p db.Pull, numbers []int64) {
	if p.BaseRef != sc.repo.DefaultBranch {
		return
	}
	err := savepoint(ctx, func(ctx context.Context) error {
		via, err := json.Marshal(map[string]any{"pull": i.Number})
		if err != nil {
			return err
		}
		closed, err := q(ctx).CloseIssues(ctx, db.CloseIssuesParams{Pull: i.ID, RepoID: sc.rid, Numbers: numbers, Via: via, At: s.now()})
		if err != nil {
			return err
		}
		for _, c := range closed {
			in := sc
			if c.RepoID != sc.rid {
				row, err := q(ctx).GetRepo(ctx, c.RepoID)
				if err != nil {
					return err
				}
				in = scope{repo: fromGetRepo(row), rid: c.RepoID, p: sc.p}
			}
			is, err := s.getIssue(ctx, in, c.Number)
			if err != nil {
				return err
			}
			out, err := s.issueAPI(ctx, in, is)
			if err != nil {
				return err
			}
			if err := s.record(ctx, AuditRecord{Event: "issue.updated", Operation: "mergePull", Resource: "issue:" + c.IssueID.String(),
				Detail: map[string]any{"number": c.Number, "changed": []string{"issue.closed"}, "pull": i.ID}}, ""); err != nil {
				return err
			}
			emitIn(ctx, in.repo, "issue.closed", issuePerm(is.Confidential), map[string]any{"issue": out})
			if _, err := s.readyToClose(ctx, in, is); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		slog.Warn("refs: closing a merged pull request's issues", "repo", sc.repo.ID, "pull", i.Number, "err", err)
	}
}

// closePushed closes, as actor, the issues that commits pushed to a repo's
// default branch close, and those that pull, which they merged, does.
// Best effort, as its callers' own work is done.
func (s *Server) closePushed(ctx context.Context, qs *db.Queries, r *repoRow, actor uuid.UUID, pull *uuid.UUID, numbers []int64, via map[string]any, op string) {
	v, err := json.Marshal(via)
	if err == nil {
		_, err = qs.WorkerCloseIssues(ctx, db.WorkerCloseIssuesParams{Actor: actor, Pull: pull, RepoID: uuid.MustParse(r.ID),
			Numbers: numbers, Via: v, Operation: op, At: s.now()})
	}
	if err != nil {
		slog.Warn("refs: closing issues", "repo", r.ID, "op", op, "err", err)
	}
}

// refLinks are the links in bodies of repo: to the issues and pull requests
// they name that the caller can read, and the people and teams they
// mention that the caller can see. The rest stays text, so a name nobody
// has and one the caller may not know of look the same.
func (s *Server) refLinks(ctx context.Context, repo *repoRow, bodies []string) ([][]markup.Link, error) {
	type key struct {
		owner, repo string
		number      int64
	}
	found := make([]mdrefs.Found, len(bodies))
	arg := db.RefLinksParams{RepoID: uuid.MustParse(repo.ID), Owners: []string{}, Names: []string{}, Numbers: []int64{}}
	seen := map[key]bool{}
	var keys []key
	people, teams := map[string]string{}, map[string]string{} // lower-case name to its path; "" until found
	for i, b := range bodies {
		found[i] = mdrefs.Markdown(b, s.baseURL)
		for _, r := range found[i].Refs {
			k := key{strings.ToLower(r.Owner), strings.ToLower(r.Repo), r.Number}
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
				arg.Owners, arg.Names, arg.Numbers = append(arg.Owners, r.Owner), append(arg.Names, r.Repo), append(arg.Numbers, r.Number)
			}
		}
		for _, m := range found[i].Mentions {
			if m.Team == "" {
				people[strings.ToLower(m.Login)] = ""
			} else {
				teams[strings.ToLower(m.Login+"/"+m.Team)] = ""
			}
		}
	}
	targets := map[key]markup.Link{}
	if len(keys) > 0 {
		rows, err := q(ctx).RefLinks(ctx, arg)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			page := "issues"
			if r.Kind == "pull" {
				page = "pulls"
			}
			targets[keys[r.Ord-1]] = markup.Link{Title: r.Title, Href: "/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Repo) + "/" +
				page + "/" + strconv.FormatInt(r.Number, 10)}
		}
	}
	names := func(m map[string]string) []string {
		out := make([]string, 0, len(m))
		for n := range m {
			out = append(out, n)
		}
		return out
	}
	if len(people) > 0 {
		rows, err := q(ctx).MentionedPeople(ctx, names(people))
		if err != nil {
			return nil, err
		}
		for _, l := range rows {
			people[strings.ToLower(l)] = "/" + url.PathEscape(l)
		}
	}
	if len(teams) > 0 {
		rows, err := q(ctx).MentionedTeams(ctx, names(teams))
		if err != nil {
			return nil, err
		}
		for _, t := range rows {
			teams[strings.ToLower(t.Org+"/"+t.Slug)] = "/organizations/" + url.PathEscape(t.Org) + "/settings/teams/" + url.PathEscape(t.Slug)
		}
	}
	out := make([][]markup.Link, len(bodies))
	for i, f := range found {
		for _, r := range f.Refs {
			if l, ok := targets[key{strings.ToLower(r.Owner), strings.ToLower(r.Repo), r.Number}]; ok {
				l.Start, l.End = r.Start, r.End
				out[i] = append(out[i], l)
			}
		}
		for _, m := range f.Mentions {
			href := people[strings.ToLower(m.Login)]
			if m.Team != "" {
				href = teams[strings.ToLower(m.Login+"/"+m.Team)]
			}
			if href != "" {
				out[i] = append(out[i], markup.Link{Start: m.Start, End: m.End, Href: href})
			}
		}
		// Refs and mentions, each in order: together in order too.
		slices.SortFunc(out[i], func(a, b markup.Link) int { return a.Start - b.Start })
	}
	return s.withAutolinks(ctx, repo, bodies, out)
}

// workerRepo is as much of a repo as a worker needs to name it and read
// its git.
func workerRepo(id uuid.UUID, gitdb int64, owner, name string) *repoRow {
	return &repoRow{ID: id.String(), GitdbID: gitdb, Owner: owner, Name: name}
}
