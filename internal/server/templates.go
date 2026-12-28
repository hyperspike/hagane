package server

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/markup"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/templates"
)

// Issue and pull request templates (docs/design/collaboration.md, C3),
// read from the default branch each time.

// entries are a directory's, or none when it isn't there.
func (s *Server) entries(ctx context.Context, key RepoKey, commit, dir string) ([]api.TreeEntry, error) {
	tv, _, err := s.git.TreeView(ctx, key, commit, dir, "", 200, false)
	if isNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, gitError(err)
	}
	return tv.Entries, nil
}

// blobUpTo is a file's first max+1 bytes: more than max is too large.
func (s *Server) blobUpTo(ctx context.Context, key RepoKey, commit, path string, max int64) ([]byte, error) {
	r, _, _, err := s.git.RawBlob(ctx, key, commit, path)
	if err != nil {
		return nil, gitError(err)
	}
	b, err := io.ReadAll(io.LimitReader(r, max+1))
	if err != nil {
		return nil, gitError(err)
	}
	return b, nil
}

func isFile(e api.TreeEntry) bool {
	return e.Mode == api.TreeEntryModeN100644 || e.Mode == api.TreeEntryModeN100755
}

// templatePaths finds the default branch's templates: its tip, the issue
// templates' directory's files, and the pull request template.
func (s *Server) templatePaths(ctx context.Context) (tip string, issues []api.TreeEntry, pull string, err error) {
	r := s.repoFrom(ctx)
	tip, ok, err := s.git.Branch(ctx, r.key(), r.DefaultBranch)
	if err != nil {
		return "", nil, "", gitError(err)
	}
	if !ok {
		return "", nil, "", nil
	}
	root, err := s.entries(ctx, r.key(), tip, "")
	if err != nil {
		return "", nil, "", err
	}
	// An agent is given no template the repo hides from it: not to read,
	// and not to fill an issue or a pull request with.
	hid, err := s.hidden(ctx)
	if err != nil {
		return "", nil, "", err
	}
	for _, dir := range templates.Dirs {
		in := root
		if dir != "" {
			if !slices.ContainsFunc(root, func(e api.TreeEntry) bool { return e.Name == dir && e.Mode == api.TreeEntryModeN040000 }) {
				continue
			}
			if in, err = s.entries(ctx, r.key(), tip, dir); err != nil {
				return "", nil, "", err
			}
		}
		for _, e := range in {
			switch {
			case hid.Hidden(e.Path):
			case issues == nil && e.Mode == api.TreeEntryModeN040000 && templates.IsIssueDir(e.Name):
				if issues, err = s.entries(ctx, r.key(), tip, e.Path); err != nil {
					return "", nil, "", err
				}
			case pull == "" && isFile(e) && templates.IsPull(e.Name):
				pull = e.Path
			}
		}
		if issues != nil && pull != "" {
			break
		}
	}
	issues, _ = dropHidden(hid, issues, func(e api.TreeEntry) []string { return []string{e.Path} })
	return tip, issues, pull, nil
}

func (s *Server) GetRepoTemplates(ctx context.Context, req api.GetRepoTemplatesRequestObject) (api.GetRepoTemplatesResponseObject, error) {
	r := s.repoFrom(ctx)
	out := api.RepoTemplates{Issues: []api.IssueTemplate{}, BlankIssuesEnabled: true, ContactLinks: []api.ContactLink{}}
	tip, files, pull, err := s.templatePaths(ctx)
	if err != nil {
		return nil, err
	}
	out.CommitId = tip
	html := func(src string) (string, error) {
		if req.Params.Render != "html" || strings.TrimSpace(src) == "" {
			return "", nil
		}
		h, err := s.render(ctx, src, markup.Base{Owner: r.Owner, Repo: r.Name, Ref: r.DefaultBranch,
			Raw: mountFrom(ctx) + "/repos/" + url.PathEscape(r.Owner) + "/" + url.PathEscape(r.Name) + "/raw"})
		if err != nil {
			return "", internalError(err)
		}
		return h, nil
	}
	for _, e := range files {
		if !isFile(e) || !templates.IsConfig(e.Name) && !templates.IsIssue(e.Name) {
			continue
		}
		config := templates.IsConfig(e.Name)
		if !config && len(out.Issues) == templates.MaxFiles {
			continue
		}
		b, err := s.blobUpTo(ctx, r.key(), tip, e.Path, templates.MaxSize)
		if err != nil {
			return nil, err
		}
		if config {
			c, err := templates.ParseConfig(b)
			if err != nil {
				out.ConfigError = err.Error()
			}
			out.BlankIssuesEnabled = c.Blank
			for _, l := range c.Links {
				out.ContactLinks = append(out.ContactLinks, api.ContactLink{Name: l.Name, Url: l.URL, About: l.About})
			}
			continue
		}
		t, err := templates.ParseIssue(e.Name, b)
		a := api.IssueTemplate{File: e.Name, Path: e.Path, Name: t.Name, About: t.About, Title: t.Title, Body: t.Body,
			Labels: append([]string{}, t.Labels...), Assignees: append([]string{}, t.Assignees...), Type: t.Type}
		if err != nil {
			a.Error = err.Error()
		}
		for _, f := range t.Fields {
			x := api.TemplateField{Type: api.TemplateFieldType(f.Type), Id: f.ID, Label: f.Label, Description: f.Description,
				Placeholder: f.Placeholder, Value: f.Value, Render: f.Render, Multiple: f.Multiple, Required: f.Required}
			src := f.Description
			if f.Type == "markdown" {
				src = f.Value
			}
			if x.Html, err = html(src); err != nil {
				return nil, err
			}
			for _, o := range f.Options {
				x.Options = append(x.Options, api.TemplateOption{Label: o.Label, Required: o.Required})
			}
			if f.Default >= 0 {
				x.Default = f.Options[f.Default].Label
			}
			a.Fields = append(a.Fields, x)
		}
		out.Issues = append(out.Issues, a)
	}
	if pull != "" {
		b, err := s.blobUpTo(ctx, r.key(), tip, pull, templates.MaxSize)
		if err != nil {
			return nil, err
		}
		out.PullRequest = api.PullTemplate{Path: pull}
		if out.PullRequest.Body, err = templates.ParsePull(b); err != nil {
			out.PullRequest.Error = err.Error()
		}
	}
	return api.GetRepoTemplates200JSONResponse(out), nil
}

// issueTemplate reads one issue template of the default branch, by file.
func (s *Server) issueTemplate(ctx context.Context, sc scope, file string) (templates.Issue, error) {
	none := templates.Issue{}
	if !sc.has("repo.contents.read") {
		return none, problem(http.StatusForbidden, "forbidden", "Using a template needs repo.contents.read.")
	}
	tip, files, _, err := s.templatePaths(ctx)
	if err != nil {
		return none, err
	}
	n := slices.IndexFunc(files, func(e api.TreeEntry) bool { return e.Name == file && isFile(e) && templates.IsIssue(e.Name) })
	if n < 0 {
		return none, problem(http.StatusBadRequest, "unknown_template", "The default branch has no issue template "+file+".")
	}
	b, err := s.blobUpTo(ctx, sc.repo.key(), tip, files[n].Path, templates.MaxSize)
	if err != nil {
		return none, err
	}
	t, err := templates.ParseIssue(file, b)
	if err != nil {
		return none, problem(http.StatusBadRequest, "broken_template", "The issue template "+file+" can't be used: "+err.Error()+".")
	}
	return t, nil
}

// applyTemplate sets t's labels and assignees on i, which the caller has
// just opened and nothing has happened to: asked are the labels they chose
// themselves, which win over t's of the same exclusive scope. It leaves
// out what the repo doesn't have, and from a confidential issue the
// assignees who don't read those anyway. It returns the labels it set.
func (s *Server) applyTemplate(ctx context.Context, sc scope, i db.Issue, t templates.Issue, asked []db.Label) ([]db.Label, error) {
	want := make([]string, len(t.Labels))
	for n, l := range t.Labels {
		want[n] = strings.ToLower(l)
	}
	rows, err := q(ctx).LabelsByName(ctx, db.LabelsByNameParams{RepoID: sc.rid, Names: want})
	if err != nil {
		return nil, internalError(err)
	}
	var labels []db.Label
	ids := []uuid.UUID{}
	for _, l := range rows {
		if l.ArchivedAt == nil && oneOfEachScope(append(append(slices.Clone(asked), labels...), l)) == nil {
			labels, ids = append(labels, l), append(ids, l.ID)
		}
	}
	people, logins := []uuid.UUID{}, []string{}
	for _, login := range t.Assignees {
		if len(people) == maxAssignees {
			break
		}
		v, err := q(ctx).IssueAssignee(ctx, db.IssueAssigneeParams{RepoID: sc.rid, Login: strings.TrimPrefix(login, "@")})
		if err != nil {
			return nil, internalError(err)
		}
		if id, err := uuid.Parse(v); err == nil && !slices.Contains(people, id) {
			people, logins = append(people, id), append(logins, strings.TrimPrefix(login, "@"))
		}
	}
	if len(ids)+len(people) == 0 {
		return nil, nil
	}
	assigned, err := q(ctx).ApplyIssueTemplate(ctx, db.ApplyIssueTemplateParams{IssueID: i.ID, Labels: ids, Assignees: people})
	if err != nil {
		return nil, internalError(err)
	}
	for _, l := range labels {
		if err := s.timeline(ctx, sc, i.ID, "labeled", map[string]any{"label": map[string]any{"name": l.Name, "color": l.Color}}); err != nil {
			return nil, internalError(err)
		}
	}
	for n, login := range logins {
		if !slices.Contains(assigned, people[n]) {
			continue
		}
		if err := s.timeline(ctx, sc, i.ID, "assigned", map[string]any{"assignee": login}); err != nil {
			return nil, internalError(err)
		}
	}
	return labels, nil
}
