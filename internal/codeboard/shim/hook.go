package shim

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Hook kind and operations (docs/decisions/hook-guard-daemon.md).
const (
	KindHook    = "hook"
	HookOpGuard = "guard"
)

// HookTimeout bounds a hook's whole exchange with the daemon, dial
// included, before the caller runs the hook in process instead.
const HookTimeout = 300 * time.Millisecond

// HookResult is the daemon's answer to a hook preamble: what the hook
// prints on stdout, "" for nothing.
type HookResult struct {
	Output string `json:"output"`
}

// Hook asks the running daemon to answer one hook call with payload, the
// agent host's hook input. It never starts a daemon: that would add
// seconds to a tool call. Any error (no daemon, a timeout, a daemon that
// does not know the operation) means the caller should run the hook in
// process.
func Hook(paths DaemonPaths, build Build, op string, payload []byte, strict bool, timeout time.Duration) (string, error) {
	if timeout <= 0 {
		timeout = HookTimeout
	}
	if !json.Valid(payload) {
		return "", errors.New("the hook payload is not JSON")
	}
	deadline := time.Now().Add(timeout)
	conn, err := Dial(Config{Paths: paths}, false)
	if err != nil {
		return "", err
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetDeadline(deadline)
	p := Preamble{Protocol: Protocol, Kind: KindHook, Build: build, Op: op, Hook: payload, Strict: strict}
	if err := WriteLine(conn, p); err != nil {
		return "", err
	}
	var reply Reply
	if err := ReadLine(bufio.NewReader(conn), &reply); err != nil {
		return "", err
	}
	if !reply.OK {
		return "", fmt.Errorf("%s: %s", reply.Code, reply.Error)
	}
	var res HookResult
	if err := json.Unmarshal(reply.Result, &res); err != nil {
		return "", err
	}
	return res.Output, nil
}
