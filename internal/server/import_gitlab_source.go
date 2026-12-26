package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/gitlab"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// GitLab as a source (docs/design/importers.md §8, M5): a connection is a
// token, a group's or a person's, sent as a bearer. Its projects are found
// by their whole path, subgroups and all. The worker plans, fetches and
// reads one through these; what it reads is gitlabRepo's.

const (
	gitlabHost = "https://gitlab.com"
	// gitlabMoves is how many merge requests' heads are moved at once.
	gitlabMoves = 1000
)

// gitlabClient signs in to GitLab with a token, in the clear.
func (s *Server) gitlabClient(host, token string) (*gitlab.Client, error) {
	h, err := gitlab.ParseHost(host, s.imports.Insecure)
	if err != nil {
		return nil, err
	}
	return &gitlab.Client{Host: h, HTTP: s.imports.HTTP, Now: s.now, Auth: func(context.Context) (string, error) { return token, nil }}, nil
}

// openGitlab is gitlabClient for a stored connection, with its token. An
// OAuth connection's token is lent for need, and the client borrows it
// again as it goes; its sealed secret is read under its lock, not taken
// from the caller.
func (s *Server) openGitlab(ctx context.Context, id uuid.UUID, host, auth, sealed string, need time.Duration) (*gitlab.Client, string, error) {
	if auth == "oauth" {
		h, err := gitlab.ParseHost(host, s.imports.Insecure)
		if err != nil {
			return nil, "", err
		}
		tok, until, err := s.gitlabOauthToken(ctx, id, host, max(need, oauthCall))
		if err != nil {
			return nil, "", err
		}
		return &gitlab.Client{Host: h, HTTP: s.imports.HTTP, Now: s.now, Auth: s.gitlabOauthAuth(id, host, tok, until)}, tok, nil
	}
	v, err := s.seal.Open(ctx, sealed, secrets.AAD("import_connections", "secret", id.String()))
	if err != nil {
		slog.Error("imports: open a connection's secret", "connection", id, "err", err)
		return nil, "", problem(http.StatusServiceUnavailable, "secret_store_unavailable", "The secret store didn't answer. Try again.")
	}
	c, err := s.gitlabClient(host, v)
	return c, v, err
}

// gitlabScopes are what importing needs of a token: the API, read, and
// git over HTTP. api covers both.
func gitlabScopes(have []string) error {
	api, read, git := slices.Contains(have, "api"), slices.Contains(have, "read_api"), slices.Contains(have, "read_repository") || slices.Contains(have, "write_repository")
	switch {
	case api || read && git:
		return nil
	case !read:
		return errors.New("The token needs the read_api scope.") //nolint:staticcheck // shown to a person
	}
	return errors.New("The token needs the read_repository scope, for git.") //nolint:staticcheck // shown to a person
}

// tryGitlab signs in, and says as whom. A token GitLab won't describe (an
// OAuth one, or an old GitLab) is taken on its word.
func tryGitlab(ctx context.Context, c *gitlab.Client) (sourceAccount, error) {
	a, err := c.User(ctx)
	if err != nil {
		return sourceAccount{}, err
	}
	who := sourceAccount{account: a.Login}
	t, err := c.Token(ctx)
	switch {
	case err == nil:
		who.expires = t.Expires
		return who, gitlabScopes(t.Scopes)
	case importer.Status(err) == http.StatusNotFound || importer.Status(err) == http.StatusForbidden:
		return who, nil
	}
	return who, err
}

// gitlabSourceName is a repo's name here by default, for a project's
// path: its own, after its group's when the group is a subgroup, since
// orgs here don't nest (§10).
func gitlabSourceName(path string) string {
	parts := strings.Split(path, "/")
	if len(parts) <= 2 {
		return parts[len(parts)-1]
	}
	return parts[len(parts)-2] + "-" + parts[len(parts)-1]
}

// gitlabGroup is the group a project at path is in: its whole path.
func gitlabGroup(path string) string {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return ""
	}
	return path[:i]
}

// gitlab signs in to the job's GitLab and reads its project.
func (j *importJob) gitlab(ctx context.Context) (*gitlab.Client, gitlab.Project, string, error) {
	return j.gitlabFor(ctx, oauthCall)
}

// gitlabFor is gitlab, with the token lent for need.
func (j *importJob) gitlabFor(ctx context.Context, need time.Duration) (*gitlab.Client, gitlab.Project, string, error) {
	c, tok, err := j.s.openGitlab(ctx, j.c.ConnectionID, j.c.Host, j.c.Auth, j.c.Secret, need)
	if err != nil {
		return nil, gitlab.Project{}, "", err
	}
	p, err := c.Project(ctx, j.c.Source)
	if importer.Status(err) == http.StatusNotFound {
		err = importFatal("The connection can't read " + j.c.Source + ", or there is no such project.")
	}
	return c, p, tok, err
}

// gitlabRepoOf is the job's project, as the worker reads it.
func (j *importJob) gitlabRepoOf(c *gitlab.Client, p gitlab.Project) *gitlabRepo {
	return &gitlabRepo{importJob: j, r: &gitlab.Reader{Client: c, Project: p.ID}, at: gitlab.Place{Web: c.Host.Web(), Project: p.FullPath},
		noIssues: p.Issues == "disabled", noMerges: p.Merges == "disabled"}
}

// gitlabBranch is a project's default branch, if it may be one here.
func gitlabBranch(p gitlab.Project) string {
	if !validBranch(p.DefaultBranch) {
		return importNoBranch
	}
	return p.DefaultBranch
}

func (j *importJob) planGitlab(ctx context.Context) error {
	c, p, _, err := j.gitlab(ctx)
	if err != nil {
		return err
	}
	if !strings.EqualFold(p.FullPath, j.c.Source) {
		return importFatal("It is at " + p.FullPath + " now. Use that path.")
	}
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
	// Below Planner, GitLab leaves confidential issues and internal notes
	// out of every listing, and says nothing of it (§7).
	if p.Access() < gitlab.Planner {
		note(api.ImportNoteError, "role", "The connection's role in the project is below Planner, so GitLab would hide its confidential issues and internal notes without saying so. Give it Planner or above.")
		return j.planned(ctx, p, notes, false)
	}
	if p.Statistics != nil && p.Statistics.Repository>>10 > importMaxKiB {
		note(api.ImportNoteError, "too_large", fmt.Sprintf("It is about %d GiB, and at most %d can be brought.", p.Statistics.Repository>>30, importMaxKiB>>20))
	}
	if p.Visibility != "public" && j.c.Visibility != "private" {
		note(api.ImportNoteWarning, "wider", "It is "+p.Visibility+" there, and will be "+j.c.Visibility+" here.")
	}
	if strings.Count(p.FullPath, "/") > 1 {
		note(api.ImportNoteInfo, "subgroup", "It is in a subgroup there. Orgs here don't nest, so it comes into this org as "+j.c.Name+".")
	}
	lfs := false
	if p.LFS && !p.Empty {
		attrs, err := c.File(ctx, p.ID, ".gitattributes", p.DefaultBranch)
		if err != nil {
			return err
		}
		lfs = strings.Contains(attrs, "filter=lfs")
	}
	switch {
	case lfs && j.s.blobs == nil:
		note(api.ImportNoteWarning, "lfs_off", "It keeps files in Git LFS. They won't come over, as this server has nowhere to keep them: the repository will have pointers in their place.")
	case lfs:
		note(api.ImportNoteInfo, "lfs", "It keeps files in Git LFS. They come over last, old versions too.")
	}
	if !p.Empty {
		ci, err := c.File(ctx, p.ID, ".gitlab-ci.yml", p.DefaultBranch)
		if err != nil {
			return err
		}
		if ci != "" {
			note(api.ImportNoteWarning, "gitlab_ci", "Its .gitlab-ci.yml comes over as a file. Nothing runs it here: Actions run workflows in .hagane/workflows.")
		}
	}
	g := j.gitlabRepoOf(c, p)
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
	issues, merges := many(n.Issues, "issue"), many(n.Pulls, "merge request")
	if g.noIssues {
		issues = "no issues, which are turned off there"
	}
	if g.noMerges {
		merges = "no merge requests, which are turned off there"
	}
	note(api.ImportNoteInfo, "brings", "Branches, tags, labels and milestones come over, with "+merges+" and "+issues+".")
	note(api.ImportNoteInfo, "numbers", "Issues and merge requests have one sequence of numbers here, so they are numbered again in the order they were made. References in their text are rewritten to match, the old addresses lead to the new ones, and a commit from before the import closes the issue it meant.")
	note(api.ImportNoteInfo, "internal", "Internal notes come as confidential comments. Those in threads on a merge request's lines don't, and are counted.")
	note(api.ImportNoteInfo, "planning", "Parent and child work items, links, weights and custom fields come over where there is a place for them here. What has none is counted.")
	note(api.ImportNoteInfo, "leaves", "Releases, snippets, time tracking and the wiki don't, in this version.")
	if n.Pulls > 0 {
		note(api.ImportNoteInfo, "reviews", "Approvals from there are shown, and count toward no merge here.")
	}
	if p.Archived {
		note(api.ImportNoteInfo, "archived", "It is archived there, and will be here.")
	}
	switch es, err := g.groupEpics(ctx); {
	case err != nil:
		return err
	case !g.epics:
	case len(es) == 0:
		note(api.ImportNoteWarning, "epics", "It was chosen for the epics of "+gitlabGroup(p.FullPath)+", but GitLab shows none: the group has none, or its plan has no epics.")
	default:
		note(api.ImportNoteInfo, "epics", fmt.Sprintf("The %d epics of %s come here as issues of type Epic, numbered after its own, with their child epics and issues as sub-issues. Their comments don't.", len(es), gitlabGroup(p.FullPath)))
	}
	return j.planned(ctx, p, notes, lfs)
}

// planned keeps what the plan found.
func (j *importJob) planned(ctx context.Context, p gitlab.Project, notes []api.ImportNote, lfs bool) error {
	b, err := json.Marshal(notes)
	if err != nil {
		return err
	}
	return held(j.q.ImportPlanned(ctx, db.ImportPlannedParams{ID: j.c.ID, Lease: j.c.Lease, Description: cut(p.Description, 2048),
		DefaultBranch: gitlabBranch(p), Topics: importTopics(p.Topics), Archived: p.Archived, HasLfs: lfs, Plan: b, Now: j.s.now()}))
}

// fetchGitlab numbers the project's issues and merge requests, then brings
// its branches and tags, and merge requests' heads under their numbers
// here. GitLab keeps a head at refs/merge-requests/N/head, by its own
// number; a refspec can't renumber, so they come to refs/import/mr/, and
// are moved from there (§9).
func (j *importJob) fetchGitlab(ctx context.Context) error {
	c, p, tok, err := j.gitlabFor(ctx, oauthFetch)
	if err != nil {
		return err
	}
	g := j.gitlabRepoOf(c, p)
	if err := g.number(ctx); err != nil {
		return err
	}
	names := func(kind string) ([]string, error) {
		out, all, err := c.RefNames(ctx, p.ID, kind, importRefs)
		if err == nil && !all {
			err = importFatal(fmt.Sprintf("It has more than %d %s, which is more than can be brought.", importRefs, kind))
		}
		return out, err
	}
	key, branch := RepoKey{ID: j.c.RepoID.String(), GitdbID: j.c.GitdbID}, gitlabBranch(p)
	report, err := j.fetchRefs(ctx, key, branch, j.c.Host+"/"+p.FullPath+".git", "oauth2", tok, names,
		[]string{"+refs/merge-requests/*/head:" + gitlabHeads + "*/head"})
	if err != nil {
		return err
	}
	if err := j.moveGitlabHeads(ctx, key); err != nil {
		return err
	}
	return j.finishFetch(ctx, key, branch, report)
}

// gitlabHeads is where merge requests' heads wait to be moved.
const gitlabHeads = "refs/import/mr/"

// moveGitlabHeads moves each merge request's head to its number here.
func (j *importJob) moveGitlabHeads(ctx context.Context, key RepoKey) error {
	for after := int64(0); ; {
		rows, err := j.q.ImportMerges(ctx, db.ImportMergesParams{ID: j.c.ID, Lease: j.c.Lease, After: after, Lim: gitlabMoves})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		var us []RefUpdate
		for _, r := range rows {
			after = r.Iid
			from := gitlabHeads + strconv.FormatInt(r.Iid, 10) + "/head"
			sha, ok, err := j.s.git.Ref(ctx, key, from)
			if err != nil {
				return err
			}
			if !ok {
				continue // deleted there: the pull request comes without its diff, and is counted
			}
			cur, _, err := j.s.git.Ref(ctx, key, pullRef(r.Number))
			if err != nil {
				return err
			}
			us = append(us, RefUpdate{Name: from, Old: sha, Full: true})
			if cur != sha {
				us = append(us, RefUpdate{Name: pullRef(r.Number), Old: cur, New: sha, Full: true})
			}
		}
		if len(us) > 0 {
			if err := j.s.git.UpdateRefs(ctx, key, us...); err != nil {
				return err
			}
		}
	}
}

// --- connections ---

// tryConnection signs in with a new secret for a connection of kind, and
// says as whom, or why not as a 400.
func (s *Server) tryConnection(ctx context.Context, kind, host, auth string, appID int64, secret string) (sourceAccount, error) {
	if giteaKind(kind) {
		c, err := s.giteaClient(kind, host, secret)
		if err != nil {
			return sourceAccount{}, invalid("host", err.Error())
		}
		who, err := tryGitea(ctx, c)
		if err != nil {
			return who, invalid("token", sourceError(err))
		}
		return who, nil
	}
	if kind == "gitlab" {
		c, err := s.gitlabClient(host, secret)
		if err != nil {
			return sourceAccount{}, invalid("host", err.Error())
		}
		who, err := tryGitlab(ctx, c)
		if err != nil {
			return who, invalid("token", sourceError(err))
		}
		return who, nil
	}
	c, err := s.importSource(host, auth, appID, secret)
	if err != nil {
		return sourceAccount{}, invalid("private_key", err.Error())
	}
	who, err := trySource(ctx, c, auth, appID)
	if err != nil {
		return who, invalid("auth", sourceError(err))
	}
	return who, nil
}

func (s *Server) createGitlabConnection(ctx context.Context, eid uuid.UUID, b *api.CreateImportConnectionJSONRequestBody) (api.CreateImportConnectionResponseObject, error) {
	if b.Auth != api.ImportAuthToken || b.Token == "" || b.AppId != 0 || b.PrivateKey != "" {
		return nil, invalid("auth", "GitLab is connected with a token alone: a group's access token, or a person's")
	}
	host := b.Host
	if host == "" {
		host = gitlabHost
	}
	h, err := gitlab.ParseHost(host, s.imports.Insecure)
	if err != nil {
		return nil, invalid("host", err.Error())
	}
	who, err := s.tryConnection(ctx, "gitlab", h.Web(), "token", 0, b.Token)
	if err != nil {
		return nil, err
	}
	out, err := s.addConnection(ctx, eid, b.Name, "gitlab", h.Web(), "token", b.Token, nil, who, b.Orgs)
	if err != nil {
		return nil, err
	}
	return api.CreateImportConnection201JSONResponse(out), nil
}

// gitlabSources lists the projects the connection is a member of, a page
// at a time; the cursor is GitLab's next page.
func (s *Server) gitlabSources(ctx context.Context, id uuid.UUID, host, auth, sealed, cursor string) (api.ListImportSourcesResponseObject, error) {
	next := ""
	if cursor != "" {
		v, err := decodeCursor(cursor)
		if err != nil {
			return nil, err
		}
		next = v
	}
	c, _, err := s.openGitlab(ctx, id, host, auth, sealed, 0)
	if err != nil {
		return nil, apiLater(err)
	}
	ps, after, err := c.ProjectsPage(ctx, next)
	if err != nil {
		return nil, problem(http.StatusServiceUnavailable, "source_unavailable", sourceError(err))
	}
	out := api.ImportSourcePage{Items: []api.ImportSource{}}
	if after != "" {
		out.NextCursor = encodeCursor(after)
	}
	for _, p := range ps {
		x := api.ImportSource{Source: p.FullPath, Name: gitlabSourceName(p.FullPath), Description: p.Description, Private: p.Visibility != "public",
			Archived: p.Archived, Fork: p.Fork != nil}
		if p.Statistics != nil {
			x.SizeKib = p.Statistics.Repository >> 10
		}
		out.Items = append(out.Items, x)
	}
	return api.ListImportSources200JSONResponse(out), nil
}
