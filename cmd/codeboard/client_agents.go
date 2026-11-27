package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"text/tabwriter"
	"time"

	"vouchersecurity.com/codeboard/internal/client"
	"vouchersecurity.com/codeboard/internal/mcp"
	codeboardv1 "vouchersecurity.com/codeboard/internal/rpc/gen/codeboard/v1"
)

const clientAgentsUsage = `usage: codeboard client agents COMMAND [flags]

  list [--all]               list your agents (--all includes retired ones)
  retire AGENT_ID            retire one of your agents; its credential stops
                             working and it can never be addressed again
  enroll --name NAME [--scope PATH]...
                             create an agent for a CI pipeline and print its
                             credential once; store it as the pipeline's
                             CODEBOARD_AGENT_TOKEN secret
  rotate                     replace the credential in CODEBOARD_AGENT_TOKEN
                             and print the new one

All commands need CODEBOARD_SERVER (or --server) and CODEBOARD_TOKEN`

// newAgent configures this worktree's agent from the environment.
func newAgent(api *client.API, server string, repo *client.Repo, repoName, scope string, logger *slog.Logger) (*client.Agent, error) {
	store, err := client.DefaultAgentStore()
	if err != nil {
		return nil, err
	}
	a := &client.Agent{API: api, Store: store, Server: server, Worktree: repo.GitDir, Name: os.Getenv("CODEBOARD_AGENT_NAME"),
		Repo: repoName, EnvToken: os.Getenv("CODEBOARD_AGENT_TOKEN"), Ephemeral: os.Getenv("CODEBOARD_AGENT_EPHEMERAL") == "1",
		Logger: logger,
		Branch: func() string {
			if h, err := repo.Head(); err == nil && h.Ref != "HEAD" {
				return h.Ref
			}
			return ""
		}}
	if scope != "" {
		a.Scopes = []string{scope}
	}
	if a.EnvToken != "" && a.Ephemeral {
		return nil, errors.New("CODEBOARD_AGENT_TOKEN and CODEBOARD_AGENT_EPHEMERAL cannot both be set")
	}
	return a, nil
}

type scopeList []string

func (s *scopeList) String() string     { return fmt.Sprint(*s) }
func (s *scopeList) Set(v string) error { *s = append(*s, v); return nil }

func clientAgentsCmd(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return errors.New(clientAgentsUsage)
	}
	cmd := args[0]
	fs := flag.NewFlagSet("client agents "+cmd, flag.ExitOnError)
	server := fs.String("server", os.Getenv("CODEBOARD_SERVER"), "Codeboard server URL")
	all := fs.Bool("all", false, "include retired agents (list)")
	name := fs.String("name", "", "agent name (enroll)")
	var scopes scopeList
	fs.Var(&scopes, "scope", "scope the agent works in (enroll; repeatable)")
	_ = fs.Parse(args[1:])
	token := os.Getenv("CODEBOARD_TOKEN")
	switch {
	case *server == "":
		return errors.New("--server or CODEBOARD_SERVER is required")
	case token == "":
		return errors.New("CODEBOARD_TOKEN is not set")
	}
	rt, err := client.TransportWithCA(os.Getenv("CODEBOARD_CA_FILE"))
	if err != nil {
		return fmt.Errorf("CODEBOARD_CA_FILE: %w", err)
	}
	api := &client.API{Base: *server, Token: token, UserAgent: "codeboard-client/" + mcp.Version,
		HTTP: &http.Client{Timeout: 5 * time.Minute, Transport: rt}}

	switch cmd {
	case "list":
		list, err := api.ListAgents(ctx, *all)
		if err != nil {
			return err
		}
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "HANDLE\tID\tREPO\tBRANCH\tSESSIONS\tLAST SEEN\tRETIRED")
		for _, a := range list {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%d\t%s\t%s\n", a.GetHandle(), a.GetId(), a.GetRepo(), a.GetBranch(),
				a.GetLiveSessions(), a.GetLastSeenAt(), a.GetRetiredAt())
		}
		return w.Flush()
	case "retire":
		if fs.NArg() != 1 {
			return errors.New("usage: codeboard client agents retire AGENT_ID")
		}
		return api.RetireAgent(ctx, fs.Arg(0))
	case "enroll":
		if *name == "" {
			return errors.New("--name is required")
		}
		res, err := api.Register(ctx, "", &codeboardv1.RegisterRequest{Name: *name, Scopes: scopes, NoSession: true})
		if err != nil {
			return err
		}
		fmt.Fprintf(os.Stderr, "enrolled %s; this credential is shown once:\n", res.GetAgent().GetHandle())
		fmt.Println(res.GetAgentToken())
		return nil
	case "rotate":
		current := os.Getenv("CODEBOARD_AGENT_TOKEN")
		if current == "" {
			return errors.New("CODEBOARD_AGENT_TOKEN must hold the agent's current credential")
		}
		api.Identity = &client.Identity{}
		api.Identity.SetToken(current)
		secret, err := api.RotateCredential(ctx)
		if err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "rotated; the old credential no longer works. New credential:")
		fmt.Println(secret)
		return nil
	}
	return fmt.Errorf("unknown agents command %q\n%s", cmd, clientAgentsUsage)
}
