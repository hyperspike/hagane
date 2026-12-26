package server

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitea"
	"github.com/hyperspike/hagane/internal/importer/github"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Gitea and Forgejo as sources (docs/design/importers.md §8, M6): a
// connection is a person's token. Their APIs are one for what an import
// reads, and as on GitHub issues and pull requests share one sequence of
// numbers, which is kept. Neither has confidential issues.

// giteaKind says whether a connection's kind is Gitea's or Forgejo's.
func giteaKind(kind string) bool { return kind == "gitea" || kind == "forgejo" }

// giteaForge is the kind's name, for a person.
func giteaForge(kind string) string {
	if kind == "forgejo" {
		return "Forgejo"
	}
	return "Gitea"
}

// giteaClient signs in with a token, in the clear.
func (s *Server) giteaClient(kind, host, token string) (*gitea.Client, error) {
	h, err := gitea.ParseHost(host, s.imports.Insecure)
	if err != nil {
		return nil, err
	}
	return &gitea.Client{Host: h, HTTP: s.imports.HTTP, Token: token, Forge: giteaForge(kind), Now: s.now}, nil
}

// openGitea is giteaClient for a stored connection, with its token.
func (s *Server) openGitea(ctx context.Context, id uuid.UUID, kind, host, sealed string) (*gitea.Client, error) {
	v, err := s.seal.Open(ctx, sealed, secrets.AAD("import_connections", "secret", id.String()))
	if err != nil {
		slog.Error("imports: open a connection's secret", "connection", id, "err", err)
		return nil, problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	return s.giteaClient(kind, host, v)
}

// tryGitea signs in, and says as whom.
func tryGitea(ctx context.Context, c *gitea.Client) (sourceAccount, error) {
	a, err := c.User(ctx)
	return sourceAccount{account: a.Login}, err
}

func (s *Server) createGiteaConnection(ctx context.Context, eid uuid.UUID, b *api.CreateImportConnectionJSONRequestBody) (api.CreateImportConnectionResponseObject, error) {
	kind, forge := string(b.Kind), giteaForge(string(b.Kind))
	if b.Auth != api.ImportAuthToken || b.Token == "" || b.AppId != 0 || b.PrivateKey != "" {
		return nil, invalid("auth", forge+" is connected with a person's token alone")
	}
	if b.Host == "" {
		return nil, invalid("host", forge+" has no address by default: give the server's")
	}
	h, err := gitea.ParseHost(b.Host, s.imports.Insecure)
	if err != nil {
		return nil, invalid("host", err.Error())
	}
	who, err := s.tryConnection(ctx, kind, h.Web(), "token", 0, b.Token)
	if err != nil {
		return nil, err
	}
	out, err := s.addConnection(ctx, eid, b.Name, kind, h.Web(), "token", b.Token, nil, who, b.Orgs)
	if err != nil {
		return nil, err
	}
	return api.CreateImportConnection201JSONResponse(out), nil
}

// giteaSources lists the repos the token may read, a page at a time; the
// cursor is Gitea's next page.
func (s *Server) giteaSources(ctx context.Context, id uuid.UUID, kind, host, sealed, cursor string) (api.ListImportSourcesResponseObject, error) {
	next := ""
	if cursor != "" {
		v, err := decodeCursor(cursor)
		if err != nil {
			return nil, err
		}
		next = v
	}
	c, err := s.openGitea(ctx, id, kind, host, sealed)
	if err != nil {
		return nil, err
	}
	rs, after, err := c.ReposPage(ctx, next)
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "source_unavailable", sourceError(err))
	}
	out := api.ImportSourcePage{Items: []api.ImportSource{}}
	if after != "" {
		out.NextCursor = encodeCursor(after)
	}
	for _, r := range rs {
		_, name, _ := strings.Cut(r.FullName, "/")
		out.Items = append(out.Items, api.ImportSource{Source: r.FullName, Name: name, Description: r.Description, Private: r.Private || r.Internal,
			Archived: r.Archived, Fork: r.Fork, SizeKib: r.SizeKiB})
	}
	return api.ListImportSources200JSONResponse(out), nil
}

// gitea signs in to the job's Gitea and reads its repo.
func (j *importJob) gitea(ctx context.Context) (*gitea.Client, gitea.Repo, error) {
	c, err := j.s.openGitea(ctx, j.c.ConnectionID, j.c.Kind, j.c.Host, j.c.Secret)
	if err != nil {
		return nil, gitea.Repo{}, err
	}
	r, err := c.Repo(ctx, j.c.Source)
	if importer.Status(err) == http.StatusNotFound {
		err = importFatal("The connection can't read " + j.c.Source + ", or there is no such repository.")
	}
	return c, r, err
}

// giteaBranch is a repo's default branch, if it may be one here.
func giteaBranch(r gitea.Repo) string {
	if !validBranch(r.DefaultBranch) {
		return importNoBranch
	}
	return r.DefaultBranch
}

func (j *importJob) planGitea(ctx context.Context) error {
	c, r, err := j.gitea(ctx)
	if err != nil {
		return err
	}
	if !strings.EqualFold(r.FullName, j.c.Source) {
		return importFatal("It is called " + r.FullName + " now. Use that name.")
	}
	forge := giteaForge(j.c.Kind)
	notes := []api.ImportNote{}
	note := func(level api.ImportNoteLevel, code, msg string) {
		notes = append(notes, api.ImportNote{Level: level, Code: code, Message: msg})
	}
	taken, err := j.q.ImportNameTaken(ctx, db.ImportNameTakenParams{OrgID: j.c.OrgID, Name: j.c.Name})
	if err != nil {
		return err
	}
	if taken {
		note(api.ImportNoteError, "name_taken", "The org has a repository named "+j.c.Name+" already. Give this one another name.")
	}
	if j.s.imports.Handoff == nil {
		note(api.ImportNoteError, "no_handoff", "This server can't lend gitdb a credential yet: its operator sets HAGANE_IMPORT_SECRETS.")
	}
	if r.SizeKiB > importMaxKiB {
		note(api.ImportNoteError, "too_large", fmt.Sprintf("It is about %d GiB, and at most %d can be brought.", r.SizeKiB>>20, importMaxKiB>>20))
	}
	if r.Mirror {
		note(api.ImportNoteWarning, "mirror", "It is a mirror there. It comes as a repository of its own, and isn't kept in step with what it mirrors.")
	}
	if (r.Private || r.Internal) && j.c.Visibility != "private" {
		note(api.ImportNoteWarning, "wider", "It isn't public there, and will be "+j.c.Visibility+" here.")
	}
	lfs := false
	if !r.Empty {
		attrs, err := c.File(ctx, r.FullName, ".gitattributes", r.DefaultBranch)
		if err != nil {
			return err
		}
		lfs = strings.Contains(attrs, "filter=lfs")
		var flows []string
		for _, dir := range actions.WorkflowDirs {
			fs, err := c.Files(ctx, r.FullName, dir, r.DefaultBranch)
			if err != nil {
				return err
			}
			for _, f := range fs {
				flows = append(flows, dir+"/"+f)
			}
		}
		if len(flows) > 0 {
			note(api.ImportNoteWarning, "workflows", "Its workflows run here from the first push after the import is finished: "+strings.Join(flows[:min(len(flows), 20)], ", ")+".")
		}
	}
	switch {
	case lfs && j.s.blobs == nil:
		note(api.ImportNoteWarning, "lfs_off", "It keeps files in Git LFS. They won't come over, as this server has nowhere to keep them: the repository will have pointers in their place.")
	case lfs:
		note(api.ImportNoteInfo, "lfs", "It keeps files in Git LFS. They come over last, old versions too.")
	}
	g := j.giteaRepoOf(c, r)
	n, err := g.Counts(ctx)
	if err != nil {
		return err
	}
	many := func(n int, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return fmt.Sprintf("%d %ss", n, one)
	}
	issues, pulls := many(n.Issues, "issue"), many(n.Pulls, "pull request")
	if !r.HasIssues {
		issues = "no issues, which are turned off there"
	}
	if !r.HasPulls {
		pulls = "no pull requests, which are turned off there"
	}
	note(api.ImportNoteInfo, "brings", "Branches, tags, labels and milestones come over, with "+pulls+" and "+issues+". They keep their numbers.")
	note(api.ImportNoteInfo, "planning", "What blocks what comes over. "+forge+" has no sub-issues, issue types or fields.")
	note(api.ImportNoteInfo, "leaves", "Releases, projects, time tracking and the wiki don't, in this version.")
	if n.Pulls > 0 {
		note(api.ImportNoteInfo, "reviews", "Approvals from there are shown, and count toward no merge here.")
	}
	if r.External != nil && r.External.URL != "" {
		note(api.ImportNoteWarning, "external_tracker", "Its issues are kept elsewhere, at "+r.External.URL+", and don't come over.")
	}
	if r.Archived {
		note(api.ImportNoteInfo, "archived", "It is archived there, and will be here.")
	}
	b, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	return held(j.q.ImportPlanned(ctx, db.ImportPlannedParams{ID: j.c.ID, Lease: j.c.Lease, Description: cut(r.Description, 2048),
		DefaultBranch: giteaBranch(r), Topics: importTopics(r.Topics), Archived: r.Archived, HasLfs: lfs, Plan: b, Now: j.s.now()}))
}

// fetchGitea brings the branches, tags and pull requests' heads, which
// Gitea keeps at refs/pull/N/head, as GitHub does.
func (j *importJob) fetchGitea(ctx context.Context) error {
	c, r, err := j.gitea(ctx)
	if err != nil {
		return err
	}
	last, err := c.Last(ctx, r.FullName)
	if err != nil {
		return err
	}
	names := func(kind string) ([]string, error) {
		out, all, err := c.RefNames(ctx, r.FullName, kind, importRefs)
		if err == nil && !all {
			err = importFatal(fmt.Sprintf("It has more than %d %s, which is more than can be brought.", importRefs, kind))
		}
		return out, err
	}
	key, branch := RepoKey{ID: j.c.RepoID.String(), GitdbID: j.c.GitdbID}, giteaBranch(r)
	report, err := j.fetchRefs(ctx, key, branch, c.Host.Web()+"/"+r.FullName+".git", "hagane", c.Token, names, importPullSpecs(last, importRefs*3/4)...)
	if err != nil {
		return err
	}
	return j.finishFetch(ctx, key, branch, report)
}

// giteaRepoOf is the job's repo, as the worker reads it.
func (j *importJob) giteaRepoOf(c *gitea.Client, r gitea.Repo) *giteaRepo {
	return &giteaRepo{c: c, full: r.FullName, siblings: map[string]string{}, noIssues: !r.HasIssues || r.External != nil, noPulls: !r.HasPulls}
}

// giteaSource is what the issues' phases read.
func (j *importJob) giteaSource(ctx context.Context) (*issueJob, error) {
	c, r, err := j.gitea(ctx)
	if err != nil {
		return nil, err
	}
	g := j.giteaRepoOf(c, r)
	rows, err := j.q.ImportSiblings(ctx, db.ImportSiblingsParams{ID: j.c.ID, Lease: j.c.Lease})
	if err != nil {
		return nil, err
	}
	for _, x := range rows {
		g.siblings[strings.ToLower(x.Source)] = x.Name
	}
	return &issueJob{importJob: j, src: g, noIssues: g.noIssues}, nil
}

// giteaRepo is a repo on Gitea or Forgejo, whose numbers are kept.
type giteaRepo struct {
	c                *gitea.Client
	full             string
	siblings         map[string]string // the import's other repos: a name there, in lower case, to the one here
	noIssues, noPulls bool
}

func (g *giteaRepo) Name() string { return g.c.Forge }

func (g *giteaRepo) There(ctx context.Context) error {
	_, err := g.c.Repo(ctx, g.full)
	return err
}

func (g *giteaRepo) Counts(ctx context.Context) (n importer.Counts, err error) {
	if !g.noIssues {
		if n.Issues, err = g.c.Count(ctx, g.full, false); err != nil {
			return n, err
		}
	}
	if !g.noPulls {
		if n.Pulls, err = g.c.Count(ctx, g.full, true); err != nil {
			return n, err
		}
	}
	n.Last, err = g.c.Last(ctx, g.full)
	return n, err
}

func (g *giteaRepo) Labels(ctx context.Context) ([]importer.Label, error) {
	return g.c.Labels(ctx, g.full)
}

func (g *giteaRepo) Milestones(ctx context.Context) ([]importer.Milestone, error) {
	return g.c.Milestones(ctx, g.full)
}

// IssuesPage lists issues and pull requests together. One of a kind that
// is turned off there is left out.
func (g *giteaRepo) IssuesPage(ctx context.Context, next string) ([]importer.Issue, string, error) {
	is, after, err := g.c.IssuesPage(ctx, g.full, next)
	if err != nil || !g.noIssues && !g.noPulls {
		return is, after, err
	}
	out := is[:0]
	for _, i := range is {
		if i.Pull && !g.noPulls || !i.Pull && !g.noIssues {
			out = append(out, i)
		}
	}
	return out, after, nil
}

func (g *giteaRepo) Issue(ctx context.Context, number int64) (importer.Issue, error) {
	return g.c.Issue(ctx, g.full, number)
}

func (g *giteaRepo) CommentsPage(ctx context.Context, next string) ([]importer.Comment, string, bool, error) {
	cs, after, err := g.c.CommentsPage(ctx, g.full, next)
	return cs, after, true, err
}

func (g *giteaRepo) Comments(ctx context.Context, number int64) ([]importer.Comment, int, error) {
	cs, err := g.c.IssueComments(ctx, g.full, number)
	return cs, 0, err
}

// number is what an issue's node names: "i" and its number.
func giteaNumber(node string) (int64, error) {
	var n int64
	if _, err := fmt.Sscanf(node, "i%d", &n); err != nil || n <= 0 {
		return 0, fmt.Errorf("%q names no issue", node)
	}
	return n, nil
}

func (g *giteaRepo) Pulls(ctx context.Context, nodes []string) ([]*importer.Pull, error) {
	out := make([]*importer.Pull, len(nodes))
	for i, node := range nodes {
		n, err := giteaNumber(node)
		if err != nil {
			return nil, err
		}
		p, err := g.c.Pull(ctx, g.full, n)
		if importer.Status(err) == http.StatusNotFound {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[i] = &p
	}
	return out, nil
}

func (g *giteaRepo) Timelines(ctx context.Context, nodes []string) ([][]importer.Event, error) {
	out := make([][]importer.Event, len(nodes))
	for i, node := range nodes {
		n, err := giteaNumber(node)
		if err != nil {
			return nil, err
		}
		es, err := g.c.Events(ctx, g.full, n)
		if err != nil && importer.Status(err) != http.StatusNotFound {
			return nil, err
		}
		out[i] = es
	}
	return out, nil
}

func (g *giteaRepo) Reactions(ctx context.Context, nodes []string) ([]importReactions, error) {
	out := make([]importReactions, len(nodes))
	for i, node := range nodes {
		rs, others, err := g.c.Reactions(ctx, g.full, node)
		if err != nil && importer.Status(err) != http.StatusNotFound {
			return nil, err
		}
		out[i] = importReactions{rs, len(rs) + others}
	}
	return out, nil
}

func (g *giteaRepo) Most() (pulls, timelines, reactions int) {
	return importOneByOne, importOneByOne, importOneByOne
}

func (g *giteaRepo) Text(_ context.Context, body string) (string, error) {
	return github.LocalizeAt(body, g.c.Host.Web(), g.full, func(r string) string { return g.siblings[strings.ToLower(r)] }), nil
}

func (g *giteaRepo) URL(_ context.Context, number int64) (string, error) {
	return fmt.Sprintf("%s/%s/issues/%d", g.c.Host.Web(), g.full, number), nil
}

func (g *giteaRepo) IssueFields(context.Context) ([]importer.IssueField, error) { return nil, nil }

func (g *giteaRepo) Relations(ctx context.Context, number int64, _, _ bool) (importer.Relations, error) {
	return g.c.Relations(ctx, g.full, number)
}

func (g *giteaRepo) ProjectsOf(context.Context, []string) ([]string, []string, error) {
	return nil, nil, nil
}

func (g *giteaRepo) Project(context.Context, string) (importer.Project, error) {
	return importer.Project{}, &importer.Error{Forge: g.c.Forge, Status: http.StatusNotFound, Message: "projects aren't brought"}
}

func (g *giteaRepo) ProjectItems(context.Context, string, string) ([]importer.ProjectItem, string, error) {
	return nil, "", nil
}
