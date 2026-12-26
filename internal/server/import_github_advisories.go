package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/github"
	"github.com/hyperspike/hagane/internal/store/db"
)

// GitHub's repository security advisories (00204) come after its issues,
// as issues of their own: confidential unless published. GitHub numbers
// them nowhere, so each takes a number past the highest here, and moves on
// if GitHub gives that number to an issue before the import is finished.
// Reading them takes the repository_advisories permission, which a token
// is asked for apart, so that an App without it imports all else.

// inAdvisories is the issues listing's cursor once GitHub's issues are
// done: no address of GitHub's starts so.
const inAdvisories = "advisories"

// advisorySource signs in for the repo's advisories; nil when the
// connection may not read them.
func (j *importJob) advisorySource(ctx context.Context) (*github.Client, string, string, error) {
	c, r, _, err := j.source(ctx, map[string]string{"metadata": "read", "repository_advisories": "read"})
	switch importer.Status(err) {
	case http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		return nil, "", "", nil
	}
	if err != nil {
		return nil, "", "", err
	}
	owner, name, _ := strings.Cut(r.FullName, "/")
	return c, owner, name, nil
}

// advisories are the repo's, read once, with their numbers here.
func (g *githubRepo) advisories(ctx context.Context) ([]importer.Issue, bool, error) {
	if g.advised {
		return g.advisoryList, g.advisoryRead, nil
	}
	c, owner, name, err := g.job.advisorySource(ctx)
	if err != nil {
		return nil, false, err
	}
	var is []importer.Issue
	readable := false
	if c != nil {
		if is, readable, err = c.Advisories(ctx, owner, name); err != nil {
			return nil, false, err
		}
	}
	g.advisoryList, g.advisoryRead, g.advised = is, readable, true
	return is, readable, nil
}

// numbered gives advisories their numbers here.
func (g *githubRepo) numbered(ctx context.Context, is []importer.Issue) error {
	if len(is) == 0 {
		return nil
	}
	ids := make([]string, len(is))
	for i, x := range is {
		ids[i] = x.ID
	}
	rows, err := g.job.q.ImportSpare(ctx, db.ImportSpareParams{ID: g.job.c.ID, Lease: g.job.c.Lease, Ids: ids})
	if err != nil {
		return err
	}
	if len(rows) != len(is) {
		return errImportLost
	}
	for i, r := range rows {
		is[i].Number = r.Number
	}
	return nil
}

// advisoryPage is the listing's last page: the advisories.
func (g *githubRepo) advisoryPage(ctx context.Context) ([]importer.Issue, string, error) {
	is, _, err := g.advisories(ctx)
	if err != nil {
		return nil, "", err
	}
	out := append([]importer.Issue{}, is...)
	return out, "", g.numbered(ctx, out)
}

// advisoryAt is the advisory that has number here, if one does.
func (g *githubRepo) advisoryAt(ctx context.Context, number int64) (importer.Issue, bool, error) {
	id, err := g.job.q.ImportAdvisory(ctx, db.ImportAdvisoryParams{ID: g.job.c.ID, Lease: g.job.c.Lease, Number: number})
	if err != nil || id == "" {
		return importer.Issue{}, false, err
	}
	is, readable, err := g.advisories(ctx)
	if err != nil {
		return importer.Issue{}, true, err
	}
	for _, x := range is {
		if x.ID == id {
			x.Number = number
			return x, true, nil
		}
	}
	if !readable {
		// Not to be taken as deleted: it can't be seen now.
		return importer.Issue{}, true, importFatal("The connection can no longer read the repository's security advisories, so it can't tell whether one that came before is still there. Give it that permission again.")
	}
	return importer.Issue{}, true, &importer.Error{Forge: "GitHub", Status: http.StatusNotFound, Message: "the advisory is gone"}
}

// advisoryNote says in the plan what of advisories comes.
func advisoryNote(is []importer.Issue, readable bool) (api.ImportNoteLevel, string) {
	if !readable {
		return api.ImportNoteWarning, "Its security advisories, and private vulnerability reports, can't be read with this connection, so they don't come. An App needs Repository security advisories: read; a token, the same, or the repo's admin."
	}
	secret := 0
	for _, i := range is {
		if i.Confidential {
			secret++
		}
	}
	if len(is) == 0 {
		return api.ImportNoteInfo, "It has no security advisories to bring."
	}
	return api.ImportNoteInfo, fmt.Sprintf("Its %d security advisories come as issues, numbered after its own; the %d not published, private vulnerability reports among them, as confidential issues. GitHub gives no comments of theirs.", len(is), secret)
}
