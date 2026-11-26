package main

import (
	"fmt"
	"io"
	"os"

	"vouchersecurity.com/codeboard/internal/client"
)

// clientHookCmd adds the session's pending signals to the agent's context.
// It runs before every prompt (and optionally after every tool call), so it
// is quick, reads only local files, and never fails the agent host: any
// problem is reported on stderr and the hook adds nothing.
func clientHookCmd(stdin io.Reader, stdout io.Writer) {
	in := client.ReadHookInput(stdin)
	dir := in.Cwd
	if dir == "" {
		dir = "."
	}
	repo, err := client.OpenRepo(dir)
	if err != nil {
		return // not a repository: nothing of ours runs here
	}
	inbox, err := client.DefaultInbox(repo.GitDir)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeboard hook:", err)
		return
	}
	host := in.SessionID
	if host == "" {
		host = os.Getenv("CLAUDE_CODE_SESSION_ID")
	}
	session, agentOnly, ok := inbox.Resolve(host)
	if !ok {
		return
	}
	sigs, err := inbox.Take(session, agentOnly)
	if err != nil {
		fmt.Fprintln(os.Stderr, "codeboard hook:", err)
		return
	}
	out, err := client.HookOutput(in.HookEventName, sigs)
	if err != nil || out == "" {
		return
	}
	_, _ = fmt.Fprintln(stdout, out)
}
