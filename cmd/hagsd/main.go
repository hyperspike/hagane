// Command hagsd is the daemon of Hagane's own CLI (docs/design/everyday.md,
// D13): the Codeboard client daemon under its own name. It serves, once
// per user, every hags process: agent hosts' MCP sessions with the local
// code graph, hooks, and hags' commands (issues, pull requests, runs,
// releases, the API). hags starts it when needed.
//
// With no command, or flags first, it runs the daemon. 'hagsd cli …' runs
// one of hags' commands in this process, which hags does when no daemon
// can be used. The Codeboard client's other commands (run, mcp, report,
// rules, diagram, check, findings, install-hooks, …) are here too.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/clientcmd"
	"github.com/hyperspike/hagane/internal/codeboard/shim"
	"github.com/hyperspike/hagane/internal/codeboard/version"
	"github.com/hyperspike/hagane/internal/hags"
)

func userAgent() string { return "hags/" + version.Version }

var profile = clientcmd.Profile{Name: "hags", Prog: "hagsd", DaemonArgs: []string{"daemon"}, UserAgent: "hags", OffEnv: "HAGS_DAEMON",
	Command: func(ctx context.Context, call client.CommandCall) int { return hags.Run(ctx, call, userAgent()) }}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") && args[0] != "-h" && args[0] != "--help" {
		args = append([]string{"daemon"}, args...)
	}
	switch args[0] {
	case "cli":
		return inProcess(ctx, args[1:], os.Stdin, os.Stdout, os.Stderr)
	case "version":
		fmt.Println(version.Version)
		return 0
	}
	err := clientcmd.Main(ctx, profile, args)
	switch {
	case err == nil:
		return 0
	case errors.Is(err, clientcmd.ErrRulesFailed) || errors.Is(err, clientcmd.ErrCheckFailed):
		return 1
	}
	fmt.Fprintln(os.Stderr, "hagsd:", err)
	var ec clientcmd.ExitCoder
	if errors.As(err, &ec) {
		return ec.ExitCode()
	}
	return 1
}

// inProcess runs one of hags' commands here, with this process's settings
// over the daemon's config file's, which it changes for 'auth login'.
func inProcess(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	dir, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(stderr, "hags:", err)
		return 1
	}
	paths, err := profile.DaemonPaths()
	if err != nil {
		fmt.Fprintln(stderr, "hags:", err)
		return 1
	}
	cfg, err := client.LoadDaemonConfig(paths.Config)
	if err != nil {
		fmt.Fprintln(stderr, "hags:", err)
		return 1
	}
	var in []byte
	if shim.CommandReadsStdin(args) {
		if in, err = io.ReadAll(io.LimitReader(stdin, shim.MaxStdin)); err != nil {
			fmt.Fprintln(stderr, "hags:", err)
			return 1
		}
	}
	setDefaults := func(env map[string]string) error {
		cfg, err := client.LoadDaemonConfig(paths.Config)
		if err != nil {
			return err
		}
		next := maps.Clone(cfg.Env)
		if next == nil {
			next = map[string]string{}
		}
		for k, v := range env {
			if v == "" {
				delete(next, k)
			} else {
				next[k] = v
			}
		}
		cfg.Env = next
		return client.SaveDaemonConfig(paths.Config, cfg)
	}
	return hags.Run(ctx, client.CommandCall{Dir: dir, Args: args, Getenv: client.LayerEnv(client.FilterEnv(client.CaptureEnv()), cfg.Env),
		Stdin: in, Stdout: stdout, Stderr: stderr, SetDefaults: setDefaults}, userAgent())
}
