package webhook

import (
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
)

// GiteaPath is where Hagane serves the part of Gitea's API that tools use
// (internal/giteacompat): the gitea format's URLs point there.
const GiteaPath = "/compat/gitea"

// Gitea makes Gitea's JSON of a repo's objects, the same in a webhook and
// in the API: a tool matches one's ids with the other's.
type Gitea struct{ t translation }

// NewGitea is for the objects of repo, at base (Hagane's URL).
func NewGitea(base string, repo api.Repository) Gitea {
	g := Gitea{translation{gitea: true, base: strings.TrimSuffix(base, "/")}}
	g.t.ctx.Repo = giteaRepo(repo)
	return g
}

func giteaRepo(r api.Repository) *repoInfo {
	i := &repoInfo{ID: r.Id.String(), Name: r.Name, Description: r.Description, Visibility: string(r.Visibility), DefaultBranch: r.DefaultBranch,
		Archived: r.Archived, Fork: r.ForkOf != uuid.Nil, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	i.Owner.Login, i.Owner.User = r.Owner.Login, string(r.Owner.Kind) == "user"
	return i
}

// NumID is the number Gitea's formats have for one of Hagane's ids.
// hagane_num_id is the same in SQL.
func NumID(id string) int64 { return numID(id) }

// Repo is the repository.
func (g Gitea) Repo() map[string]any { return g.t.repo(g.t.ctx.Repo) }

// Person is a user, bot, agent or org.
func (g Gitea) Person(login, name string) map[string]any { return g.t.owner(login, name, "") }

// Label is a label.
func (g Gitea) Label(l api.Label) map[string]any { return g.t.label(l) }

// Issue is an issue.
func (g Gitea) Issue(i api.Issue) map[string]any {
	g.t.issue = i
	return g.t.issueObj()
}

// Pull is a pull request; head is the fork its head is in, if it's in one
// and that can be seen.
func (g Gitea) Pull(p api.Pull, head *api.Repository) map[string]any {
	g.t.issue, g.t.pull = p.Issue, p
	if head != nil {
		g.t.ctx.HeadRepo = giteaRepo(*head)
	}
	return g.t.pullObj()
}

// PullIssue is a pull request as an issue.
func (g Gitea) PullIssue(p api.Pull) map[string]any {
	g.t.issue, g.t.pull, g.t.ctx.IsPull = p.Issue, p, true
	return g.t.issueObj()
}

// Comment is a comment on issue (or pull request) i.
func (g Gitea) Comment(c api.IssueComment, i api.Issue) map[string]any {
	g.t.issue, g.t.ctx.IsPull = i, i.PullRequest
	return g.t.commentObj(c, g.t.issueObj()["html_url"].(string))
}

// Release is a release.
func (g Gitea) Release(r api.Release) map[string]any { return g.t.releaseObj(r) }
