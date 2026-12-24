package server

import (
	"context"
	"fmt"
	"strings"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/importer/github"
)

// importForge is one repo at a source, as the worker asks for its issues
// and pull requests. Their numbers are the ones they have here, and nodes
// are what the forge gave for them (importer.Issue's Node). An error is as
// internal/importer has them, so its status says whether a thing is gone.
type importForge interface {
	// Name is the forge's, for a person.
	Name() string
	// There says, by an error, that the repo itself can't be read.
	There(ctx context.Context) error
	Counts(ctx context.Context) (importer.Counts, error)
	Labels(ctx context.Context) ([]importer.Label, error)
	Milestones(ctx context.Context) ([]importer.Milestone, error)
	IssuesPage(ctx context.Context, next string) ([]importer.Issue, string, error)
	Issue(ctx context.Context, number int64) (importer.Issue, error)
	// CommentsPage lists those of the whole repo. listed is false from a
	// forge that lists them only by issue.
	CommentsPage(ctx context.Context, next string) (cs []importer.Comment, after string, listed bool, err error)
	// Comments are one issue's own. withheld counts those that not all who
	// see the issue there can read, which are left out.
	Comments(ctx context.Context, number int64) (cs []importer.Comment, withheld int, err error)
	// These take up to Most at once, and answer in the same order. A pull
	// request that is gone is nil.
	Pulls(ctx context.Context, nodes []string) ([]*importer.Pull, error)
	Timelines(ctx context.Context, nodes []string) ([][]importer.Event, error)
	Reactions(ctx context.Context, nodes []string) ([]importReactions, error)
	Most() (pulls, timelines, reactions int)
	// Text is a body with what it names said as it is here.
	Text(ctx context.Context, body string) (string, error)
	// URL is the page of an issue there, by its number here.
	URL(ctx context.Context, number int64) (string, error)
}

// importReactions are those on one thing. count is how many it has there,
// where only asking tells; else -1.
type importReactions struct {
	list  []importer.Reaction
	count int
}

// githubRepo is a repo on GitHub, whose numbers are kept.
type githubRepo struct {
	c           *github.Client
	owner, name string
	siblings    map[string]string // the import's other repos: a name there, in lower case, to the one here
}

func (g *githubRepo) repo() string { return g.owner + "/" + g.name }

func (g *githubRepo) Name() string { return "GitHub" }

func (g *githubRepo) There(ctx context.Context) error {
	_, err := g.c.Repo(ctx, g.owner, g.name)
	return err
}

func (g *githubRepo) Counts(ctx context.Context) (importer.Counts, error) {
	return g.c.Counts(ctx, g.owner, g.name)
}

func (g *githubRepo) Labels(ctx context.Context) ([]importer.Label, error) {
	return g.c.Labels(ctx, g.owner, g.name)
}

func (g *githubRepo) Milestones(ctx context.Context) ([]importer.Milestone, error) {
	return g.c.Milestones(ctx, g.owner, g.name)
}

func (g *githubRepo) IssuesPage(ctx context.Context, next string) ([]importer.Issue, string, error) {
	return g.c.IssuesPage(ctx, g.owner, g.name, next)
}

func (g *githubRepo) Issue(ctx context.Context, number int64) (importer.Issue, error) {
	return g.c.Issue(ctx, g.owner, g.name, number)
}

func (g *githubRepo) CommentsPage(ctx context.Context, next string) ([]importer.Comment, string, bool, error) {
	cs, after, err := g.c.CommentsPage(ctx, g.owner, g.name, next)
	return cs, after, true, err
}

func (g *githubRepo) Comments(ctx context.Context, number int64) ([]importer.Comment, int, error) {
	cs, err := g.c.IssueComments(ctx, g.owner, g.name, number)
	return cs, 0, err
}

func (g *githubRepo) Pulls(ctx context.Context, nodes []string) ([]*importer.Pull, error) {
	return g.c.Pulls(ctx, nodes)
}

func (g *githubRepo) Timelines(ctx context.Context, nodes []string) ([][]importer.Event, error) {
	return g.c.Timelines(ctx, g.repo(), nodes)
}

func (g *githubRepo) Reactions(ctx context.Context, nodes []string) ([]importReactions, error) {
	found, err := g.c.Reactions(ctx, nodes)
	if err != nil {
		return nil, err
	}
	out := make([]importReactions, len(nodes))
	for i, n := range nodes {
		out[i] = importReactions{found[n], -1}
	}
	return out, nil
}

func (g *githubRepo) Most() (pulls, timelines, reactions int) {
	return github.MaxPulls, github.MaxTimelines, github.MaxNodes
}

func (g *githubRepo) Text(_ context.Context, body string) (string, error) {
	return github.Localize(body, g.c.Host, g.repo(), func(r string) string { return g.siblings[strings.ToLower(r)] }), nil
}

func (g *githubRepo) URL(_ context.Context, number int64) (string, error) {
	return fmt.Sprintf("%s/%s/issues/%d", g.c.Host.Web(), g.repo(), number), nil
}
