package reviewer

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/hyperspike/hagane/client"
)

// Workflow is the shipped workflow a repo adopts, for agent login
// "reviewer"; WorkflowFor names another.
//
//go:embed workflow.yml
var Workflow string

// WorkflowPath is where Setup commits it.
const WorkflowPath = ".github/workflows/hagane-reviewer.yml"

// WorkflowFor is the workflow for agent login.
func WorkflowFor(login string) string {
	return strings.Replace(Workflow, "agents: [reviewer]", "agents: ["+login+"]", 1)
}

// SetupOptions say what Setup does, as an org owner (or whoever may make
// agents and maintains the repos).
type SetupOptions struct {
	URL, Token string
	Org, Agent string
	Repos      []string
	// Commit commits the workflow to each repo's default branch; without
	// it, Setup prints it for a person to commit.
	Commit     bool
	HTTPClient *http.Client
}

// Setup makes the reviewer agent if the org hasn't one, gives it the read
// role on each repo (all a reviewer needs: it posts reviews, never code),
// names it each repo's review agent, and commits or prints the workflow.
func Setup(ctx context.Context, o SetupOptions, out io.Writer) error {
	say := func(f string, a ...any) { _, _ = fmt.Fprintf(out, f+"\n", a...) }
	opts := []client.ClientOption{client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
		r.Header.Set("Authorization", "Bearer "+o.Token)
		return nil
	})}
	if o.HTTPClient != nil {
		opts = append(opts, client.WithHTTPClient(o.HTTPClient))
	}
	c, err := client.NewClientWithResponses(strings.TrimRight(o.URL, "/")+"/api/v1", opts...)
	if err != nil {
		return err
	}
	got, err := c.GetAgentWithResponse(ctx, o.Org, o.Agent)
	switch {
	case err != nil:
		return err
	case got.StatusCode() == http.StatusOK:
		say("agent %s: already there", o.Agent)
	case got.StatusCode() == http.StatusNotFound:
		name, desc := "Reviewer", "Hagane's built-in reviewer: comments on pull requests when they're ready."
		res, err := c.CreateAgentWithResponse(ctx, o.Org, client.CreateAgent{Login: o.Agent, DisplayName: &name, Description: &desc})
		if err != nil || res.StatusCode() != http.StatusCreated {
			return fmt.Errorf("making agent %s: %w", o.Agent, apiErr(err, res))
		}
		say("agent %s: made", o.Agent)
	default:
		return fmt.Errorf("agent %s: %w", o.Agent, apiErr(nil, got))
	}
	for _, repo := range o.Repos {
		res, err := c.SetAgentRepositoryWithResponse(ctx, o.Org, o.Agent, repo, client.SetAgentRepository{Role: "read"})
		if err != nil || res.StatusCode() != http.StatusOK {
			return fmt.Errorf("%s/%s: giving %s the read role: %w", o.Org, repo, o.Agent, apiErr(err, res))
		}
		cur, err := c.GetAgentTaskSettingsWithResponse(ctx, o.Org, repo)
		if err != nil || cur.JSON200 == nil {
			return fmt.Errorf("%s/%s: the agent-task settings: %w", o.Org, repo, apiErr(err, cur))
		}
		s := *cur.JSON200
		s.RequireActions = nil
		s.ReviewAgent = &o.Agent
		set, err := c.SetAgentTaskSettingsWithResponse(ctx, o.Org, repo, s)
		if err != nil || set.StatusCode() != http.StatusOK {
			return fmt.Errorf("%s/%s: naming %s the review agent: %w", o.Org, repo, o.Agent, apiErr(err, set))
		}
		say("%s/%s: %s reviews each pull request when it's ready", o.Org, repo, o.Agent)
		if !o.Commit {
			continue
		}
		r, err := c.GetRepositoryWithResponse(ctx, o.Org, repo)
		if err != nil || r.JSON200 == nil {
			return fmt.Errorf("%s/%s: %w", o.Org, repo, apiErr(err, r))
		}
		content := WorkflowFor(o.Agent)
		cm, err := c.CommitFilesWithResponse(ctx, o.Org, repo, client.CreateCommit{Branch: r.JSON200.DefaultBranch,
			Message: "Add Hagane's reviewer workflow", Changes: []client.CommitChange{{Action: client.ChangeCreate, Path: WorkflowPath, Content: &content}}})
		if err != nil || cm.StatusCode() >= 300 {
			return fmt.Errorf("%s/%s: committing %s (commit it by hand, or through a pull request): %w", o.Org, repo, WorkflowPath, apiErr(err, cm))
		}
		say("%s/%s: committed %s to %s", o.Org, repo, WorkflowPath, r.JSON200.DefaultBranch)
	}
	if !o.Commit {
		say("\nCommit this to each repo's default branch as %s:\n\n%s", WorkflowPath, WorkflowFor(o.Agent))
	}
	return nil
}
