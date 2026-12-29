// Command hagane-reviewer is Hagane's built-in reviewer agent
// (docs/design/reviewer-agent.md). 'review' is what the shipped workflow
// runs on an agent runner, for one agent task; 'setup' is for an org owner,
// to make the reviewer agent and name it a repo's review agent; 'workflow'
// prints the workflow to commit.
//
// It is its own binary, not a hags command: hags stays the standard
// library and the daemon's protocol, and this one carries two model SDKs
// and the cloud SDKs' credential chains, which only an agent runner needs.
package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/hyperspike/hagane/internal/reviewer"
)

const usage = `usage: hagane-reviewer <command> [flags]

  review     review an agent task's pull request (the workflow runs this;
             its settings are environment variables, see the workflow)
  setup      make the reviewer agent and name it repos' review agent:
             -url URL -org ORG -repo REPO[,REPO...] [-agent reviewer] [-commit]
             with an org owner's token in HAGANE_TOKEN
  workflow   print the workflow to commit [-agent reviewer]
  notices    print the licences and notices of the third-party software
             it is built with`

// notices are the third-party licences and notices, from make notices
// (docs/licences-reviewer.csv records the same list).
//
//go:embed THIRD_PARTY_NOTICES.txt
var notices string

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = fmt.Fprintln(stdout, usage)
		return 0
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	switch args[0] {
	case "review":
		c, err := reviewer.FromEnv(os.LookupEnv)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "hagane-reviewer:", err)
			return 2
		}
		if c.OIDCAudience != "" {
			if _, err := reviewer.OIDC(ctx, c.OIDCAudience, c.OIDCFile, nil); err != nil {
				_, _ = fmt.Fprintln(stderr, "hagane-reviewer:", err)
				return 1
			}
		}
		h, err := reviewer.NewHagane(c.URL, c.Token, c.Owner, c.Repo, nil)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "hagane-reviewer:", err)
			return 1
		}
		var mo reviewer.Options
		if c.GatewayAudience != "" {
			// The gateway checks the job's ID token (agentgateway's jwtAuth).
			if mo.GatewayTokenFile, err = reviewer.IDTokens(ctx, "REVIEWER_GATEWAY_AUDIENCE", c.GatewayAudience, "", nil); err != nil {
				_, _ = fmt.Fprintln(stderr, "hagane-reviewer:", err)
				return 1
			}
		}
		newModel := func(ctx context.Context, c reviewer.Config) (reviewer.Model, error) {
			return reviewer.NewModel(ctx, c, mo)
		}
		if err := reviewer.Run(ctx, c, h, newModel, stderr); err != nil {
			return 1
		}
		return 0
	case "setup":
		fs := flag.NewFlagSet("setup", flag.ContinueOnError)
		fs.SetOutput(stderr)
		url := fs.String("url", os.Getenv("HAGANE_URL"), "Hagane's URL")
		org := fs.String("org", "", "the org")
		repos := fs.String("repo", "", "the repos, comma-separated")
		agent := fs.String("agent", "reviewer", "the agent's login")
		commit := fs.Bool("commit", false, "commit the workflow to each repo's default branch")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		tok := os.Getenv("HAGANE_TOKEN")
		if *url == "" || *org == "" || *repos == "" || tok == "" {
			_, _ = fmt.Fprintln(stderr, "hagane-reviewer setup: -url, -org, -repo and HAGANE_TOKEN are required")
			return 2
		}
		o := reviewer.SetupOptions{URL: *url, Token: tok, Org: *org, Agent: *agent, Repos: strings.Split(*repos, ","), Commit: *commit}
		if err := reviewer.Setup(ctx, o, stdout); err != nil {
			_, _ = fmt.Fprintln(stderr, "hagane-reviewer setup:", err)
			return 1
		}
		return 0
	case "notices":
		_, _ = fmt.Fprint(stdout, notices)
		return 0
	case "workflow":
		fs := flag.NewFlagSet("workflow", flag.ContinueOnError)
		fs.SetOutput(stderr)
		agent := fs.String("agent", "reviewer", "the agent's login")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		_, _ = fmt.Fprint(stdout, reviewer.WorkflowFor(*agent))
		return 0
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
