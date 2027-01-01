package hags

import (
	"context"
	"flag"
	"io"
	"slices"

	hagane "github.com/hyperspike/hagane/client"
)

// command is one of hags' commands: a group and its subcommand (none for
// api), and what runs it. Usage and the completion scripts are checked
// against this table, so a command added here can't be left out of them.
type command struct {
	group, sub string
	run        func(*cmd, []string) error
	// flags are the flags of a command hags itself answers (mcp,
	// hook-guard, daemon), whose flag sets aren't here.
	flags []string
}

// commands is the table, made in init: the completion commands read it.
var commands []command

func init() {
	commands = []command{
		{group: "issue", sub: "list", run: (*cmd).issueList},
		{group: "issue", sub: "view", run: (*cmd).issueView},
		{group: "issue", sub: "create", run: (*cmd).issueCreate},
		{group: "issue", sub: "close", run: func(c *cmd, a []string) error { return c.issueState(a, hagane.Closed) }},
		{group: "issue", sub: "reopen", run: func(c *cmd, a []string) error { return c.issueState(a, hagane.Open) }},
		{group: "issue", sub: "comment", run: (*cmd).issueComment},
		{group: "issue", sub: "evidence", run: func(c *cmd, a []string) error { return c.evidence("issues", a) }},
		{group: "pr", sub: "list", run: (*cmd).prList},
		{group: "pr", sub: "view", run: (*cmd).prView},
		{group: "pr", sub: "create", run: (*cmd).prCreate},
		{group: "pr", sub: "merge", run: (*cmd).prMerge},
		{group: "pr", sub: "checkout", run: (*cmd).prCheckout},
		{group: "pr", sub: "checks", run: (*cmd).prChecks},
		{group: "pr", sub: "comment", run: (*cmd).prComment},
		{group: "pr", sub: "review", run: (*cmd).prReview},
		{group: "pr", sub: "edit", run: (*cmd).prEdit},
		{group: "pr", sub: "diff", run: (*cmd).prDiff},
		{group: "pr", sub: "evidence", run: func(c *cmd, a []string) error { return c.evidence("pulls", a) }},
		{group: "run", sub: "list", run: (*cmd).runList},
		{group: "run", sub: "view", run: (*cmd).runView},
		{group: "run", sub: "rerun", run: (*cmd).runRerun},
		{group: "workflow", sub: "lint", run: (*cmd).workflowLint},
		{group: "release", sub: "list", run: (*cmd).releaseList},
		{group: "release", sub: "view", run: (*cmd).releaseView},
		{group: "release", sub: "create", run: (*cmd).releaseCreate},
		{group: "release", sub: "upload", run: (*cmd).releaseUpload},
		{group: "repo", sub: "view", run: (*cmd).repoView},
		{group: "project", sub: "list", run: (*cmd).projectList},
		{group: "project", sub: "view", run: (*cmd).projectView},
		{group: "project", sub: "item-add", run: (*cmd).projectItemAdd},
		{group: "chat", sub: "list", run: (*cmd).chatList},
		{group: "chat", sub: "read", run: (*cmd).chatRead},
		{group: "chat", sub: "send", run: (*cmd).chatSend},
		{group: "wiki", sub: "list", run: (*cmd).wikiList},
		{group: "wiki", sub: "view", run: (*cmd).wikiView},
		{group: "wiki", sub: "edit", run: (*cmd).wikiEdit},
		{group: "api", run: (*cmd).api},
		{group: "auth", sub: "login", run: (*cmd).authLogin},
		{group: "auth", sub: "status", run: (*cmd).authStatus},
		{group: "auth", sub: "logout", run: (*cmd).authLogout},
		{group: "completion", sub: "bash", run: func(c *cmd, a []string) error { return c.completion(a, "bash") }},
		{group: "completion", sub: "zsh", run: func(c *cmd, a []string) error { return c.completion(a, "zsh") }},
		{group: "completion", sub: "fish", run: func(c *cmd, a []string) error { return c.completion(a, "fish") }},

		// hags answers these itself (cmd/hags), and hagsd its daemon commands.
		{group: "mcp", flags: []string{"--url", "--repo"}},
		{group: "hook-guard", flags: []string{"--strict"}},
		{group: "daemon", sub: "status"},
		{group: "daemon", sub: "list"},
		{group: "daemon", sub: "add"},
		{group: "daemon", sub: "remove"},
		{group: "daemon", sub: "stop"},
	}
}

// find is group sub's command, or group's when it has no subcommands.
func find(group, sub string) *command {
	for i, k := range commands {
		if k.group == group && (k.sub == sub || k.sub == "") {
			return &commands[i]
		}
	}
	return nil
}

// groups is the table's groups, in its order, each with its subcommands.
func groups() (names []string, subs map[string][]string) {
	subs = map[string][]string{}
	for _, k := range commands {
		if _, ok := subs[k.group]; !ok {
			names = append(names, k.group)
			subs[k.group] = nil
		}
		if k.sub != "" {
			subs[k.group] = append(subs[k.group], k.sub)
		}
	}
	return names, subs
}

// cliFlag is one flag of a command, for completion.
type cliFlag struct {
	name, usage string
	isBool      bool
}

// spelling is how the flag is typed: -X for one letter, --name otherwise.
func (f cliFlag) spelling() string {
	if len(f.name) == 1 {
		return "-" + f.name
	}
	return "--" + f.name
}

// flagsOf is k's flags. It runs k with -h and nowhere to write, which
// every command answers by parsing its flags before doing anything else,
// and reads the flag set it made.
func flagsOf(k command) []cliFlag {
	if k.run == nil {
		out := make([]cliFlag, 0, len(k.flags))
		for _, f := range k.flags {
			n := f
			for len(n) > 0 && n[0] == '-' {
				n = n[1:]
			}
			out = append(out, cliFlag{name: n, isBool: f == "--strict"})
		}
		return out
	}
	c := &cmd{Call: Call{Stdout: io.Discard, Stderr: io.Discard, Getenv: func(string) string { return "" }}, ctx: context.Background()}
	var sets []*flag.FlagSet
	c.seen = func(fs *flag.FlagSet) { sets = append(sets, fs) }
	_ = k.run(c, []string{"-h"})
	var out []cliFlag
	for _, fs := range sets {
		fs.VisitAll(func(f *flag.Flag) {
			b, ok := f.Value.(interface{ IsBoolFlag() bool })
			out = append(out, cliFlag{name: f.Name, usage: f.Usage, isBool: ok && b.IsBoolFlag()})
		})
	}
	slices.SortFunc(out, func(a, b cliFlag) int {
		switch {
		case a.name < b.name:
			return -1
		case a.name > b.name:
			return 1
		}
		return 0
	})
	return slices.CompactFunc(out, func(a, b cliFlag) bool { return a.name == b.name })
}
