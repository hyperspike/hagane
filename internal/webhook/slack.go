package webhook

import (
	"fmt"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
)

// The slack format (docs/design/everyday.md, D11, 00259): an event as a
// Slack incoming webhook's message, {"text": ...} in Slack's mrkdwn, which
// Mattermost and Rocket.Chat take too. Only the events people read in a
// channel are sent; hagane_webhook_translates has the same list.

const formatSlack = "slack"

var slackEvents = map[string]bool{
	"push.created": true, "push.updated": true,
	"pull.opened": true, "pull.closed": true, "pull.reopened": true, "pull.merged": true, "pull.ready_for_review": true,
	"issue.opened": true, "issue.closed": true, "issue.reopened": true,
	"issue_comment.created": true, "pull_review.submitted": true,
	"release.published": true, "workflow_run.completed": true,
}

// slackEscape is Slack's escaping: &, < and > only.
func slackEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

func slackLink(u, text string) string {
	return "<" + strings.NewReplacer("|", "%7C", ">", "%3E", "<", "%3C").Replace(u) + "|" + slackEscape(text) + ">"
}

// slackExcerpt is a body's first lines, at most 300 characters.
func slackExcerpt(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 300 {
		s = string(r[:300]) + "…"
	}
	if s == "" {
		return ""
	}
	return "\n>" + strings.ReplaceAll(slackEscape(s), "\n", "\n>")
}

func (t *translation) slack() ([]message, error) {
	family, action, _ := strings.Cut(t.d.Type, ".")
	repo := slackLink(t.web(""), t.ctx.Repo.fullName())
	who := "*" + slackEscape(t.d.ActorLogin) + "*"
	if who == "**" {
		who = "Someone"
	}
	thread := func() string {
		kind, n, title, page := "issue", t.issue.Number, t.issue.Title, t.web(fmt.Sprintf("/issues/%d", t.issue.Number))
		if t.ctx.IsPull || family == "pull" || family == "pull_review" {
			kind, n, title, page = "pull request", t.pull.Number, t.pull.Issue.Title, t.web(fmt.Sprintf("/pulls/%d", t.pull.Number))
			if n == 0 {
				n, title = t.issue.Number, t.issue.Title
				page = t.web(fmt.Sprintf("/pulls/%d", n))
			}
		}
		return kind + " " + slackLink(page, fmt.Sprintf("#%d %s", n, title))
	}
	var text string
	switch family {
	case "push":
		var cs []pushCommit
		var total int
		_ = t.field("commits", &cs)
		_ = t.field("total_commits", &total)
		ref := strings.TrimPrefix(t.str("ref"), "refs/heads/")
		if tag, ok := strings.CutPrefix(t.str("ref"), "refs/tags/"); ok {
			text = fmt.Sprintf("%s pushed tag `%s` to %s", who, slackEscape(tag), repo)
			break
		}
		if total == 0 {
			total = len(cs)
		}
		plural := "s"
		if total == 1 {
			plural = ""
		}
		text = fmt.Sprintf("%s pushed %d commit%s to `%s` of %s", who, total, plural, slackEscape(ref), repo)
		for i, c := range cs {
			if i == 5 {
				text += fmt.Sprintf("\n…and %d more", len(cs)-5)
				break
			}
			first, _, _ := strings.Cut(c.Message, "\n")
			text += "\n• " + slackLink(t.web("/commit/"+c.ID), short(c.ID)) + " " + slackEscape(first)
		}
	case "pull":
		verb := map[string]string{"opened": "opened", "closed": "closed", "reopened": "reopened", "merged": "merged",
			"ready_for_review": "marked ready for review"}[action]
		text = fmt.Sprintf("%s %s %s in %s", who, verb, thread(), repo)
		if action == "opened" {
			text += slackExcerpt(t.pull.Issue.Body)
		}
	case "issue":
		text = fmt.Sprintf("%s %s %s in %s", who, action, thread(), repo)
		if action == "opened" {
			text += slackExcerpt(t.issue.Body)
		}
	case "issue_comment":
		var c api.IssueComment
		if err := t.field("comment", &c); err != nil {
			return nil, err
		}
		text = fmt.Sprintf("%s commented on %s in %s%s", who, thread(), repo, slackExcerpt(c.Body))
	case "pull_review":
		var r api.PullReview
		if err := t.field("review", &r); err != nil {
			return nil, err
		}
		verb := map[api.PullReviewState]string{api.ReviewApproved: "approved", api.ReviewChangesRequested: "requested changes on"}[r.State]
		if verb == "" {
			verb = "reviewed"
		}
		text = fmt.Sprintf("%s %s %s in %s%s", who, verb, thread(), repo, slackExcerpt(r.Body))
	case "release":
		var r api.Release
		if err := t.field("release", &r); err != nil {
			return nil, err
		}
		name := r.Title
		if name == "" {
			name = r.Tag
		}
		text = fmt.Sprintf("%s published %s in %s", who, slackLink(t.web("/releases/tag/"+r.Tag), name), repo)
	case "workflow_run":
		var run map[string]any
		if err := t.field("workflow_run", &run); err != nil {
			return nil, err
		}
		name, _ := run["name"].(string)
		number, _ := run["run_number"].(float64)
		conclusion, _ := run["conclusion"].(string)
		branch, _ := run["head_branch"].(string)
		mark := map[string]string{"success": "✅", "failure": "❌", "cancelled": "⏹", "timed_out": "⏱"}[conclusion]
		text = fmt.Sprintf("%s %s %s %s in %s", mark,
			slackLink(t.web(fmt.Sprintf("/actions/runs/%d", int64(number))), fmt.Sprintf("%s #%d", name, int64(number))),
			slackEscape(strings.ReplaceAll(conclusion, "_", " ")), func() string {
				if branch == "" {
					return ""
				}
				return "on `" + slackEscape(branch) + "`"
			}(), repo)
		text = strings.Join(strings.Fields(text), " ")
	default:
		return nil, fmt.Errorf("slack has no message for %s: %w", t.d.Type, errNoRetry)
	}
	return []message{{event: t.d.Type, body: obj{"text": text, "unfurl_links": false}}}, nil
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}
