package integration

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestClientSessionCost measures what coding sessions cost the client
// (docs/decisions/client-daemon.md, "Before building"): the resident memory
// of idle sessions, the time from process start to the first tools/list
// answered, and the work every session does for one commit. It runs a real
// codeboard binary against the test server, so it is opt-in:
//
//	CODEBOARD_CLIENT_BENCH=$PWD/bin/codeboard make test-integration ARGS='-run TestClientSessionCost -v'
//
// CODEBOARD_CLIENT_BENCH_MODE is "run" (each session runs `client run`,
// the default), "shim" (each runs `client shim`, served by one daemon) or
// "thin" (each runs the codeboard-shim binary next to it, likewise).
func TestClientSessionCost(t *testing.T) {
	bin := os.Getenv("CODEBOARD_CLIENT_BENCH")
	if bin == "" {
		t.Skip("set CODEBOARD_CLIENT_BENCH to a codeboard binary to measure client sessions")
	}
	bin, err := filepath.Abs(bin)
	if err != nil {
		t.Fatal(err)
	}
	mode := os.Getenv("CODEBOARD_CLIENT_BENCH_MODE")
	if mode == "" {
		mode = "run"
	}
	e := newGraphEnv(t, 0)
	for _, n := range []int{1, 3, 10} {
		t.Run(fmt.Sprintf("%s/%d", mode, n), func(t *testing.T) { benchSessions(t, e, bin, mode, n) })
	}
}

type benchProc struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	out    *bufio.Reader
	mu     sync.Mutex
	stderr bytes.Buffer
	ready  time.Duration
}

func (p *benchProc) log() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stderr.String()
}

type lockedWriter struct{ p *benchProc }

func (w lockedWriter) Write(b []byte) (int, error) {
	w.p.mu.Lock()
	defer w.p.mu.Unlock()
	return w.p.stderr.Write(b)
}

func benchSessions(t *testing.T, e *graphEnv, bin, mode string, n int) {
	g := newGitRepo(t)
	for i := range 40 {
		g.write(fmt.Sprintf("pkg/p%d/p.go", i), fmt.Sprintf("package p%d\n\nfunc F%d() int { return %d }\n", i, i, i))
	}
	g.commit("first")
	// One home per run, shared by its sessions as one user's would be.
	home := t.TempDir()
	runtime := filepath.Join(home, "run")
	if err := os.Mkdir(runtime, 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(), "HOME="+home, "XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"), "XDG_RUNTIME_DIR="+runtime,
		"CODEBOARD_SERVER="+e.url, "CODEBOARD_TOKEN="+e.writer, "CODEBOARD_SCOPE=acme/platform/payments",
		"CODEBOARD_REPO=shop", "CODEBOARD_CLIENT_SOURCE=off")

	procs := make([]*benchProc, n)
	for i := range procs {
		p := &benchProc{cmd: exec.Command(bin, "client", mode, g.dir)}
		if mode == "thin" {
			p.cmd = exec.Command(filepath.Join(filepath.Dir(bin), "codeboard-shim"), g.dir)
		}
		p.cmd.Env = append(env, fmt.Sprintf("CLAUDE_CODE_SESSION_ID=bench-%d", i))
		p.cmd.Stderr = lockedWriter{p}
		stdin, err := p.cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		stdout, err := p.cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		p.stdin, p.out = stdin, bufio.NewReader(stdout)
		start := time.Now()
		if err := p.cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = p.stdin.Close(); _ = p.cmd.Wait() })
		benchHandshake(t, p)
		p.ready = time.Since(start)
		procs[i] = p
	}
	// Let start-up syncs and registrations settle, then measure idle.
	time.Sleep(3 * time.Second)
	pids := benchPIDs(t, procs, home)
	// Proportional set size splits the binary's shared pages among the
	// processes mapping them; summing RSS would count them once each.
	var pss, anon int64
	for _, pid := range pids {
		p, a := procMem(t, pid)
		pss += p
		anon += a
	}
	before := map[int]int64{}
	for _, pid := range pids {
		before[pid] = procCPU(t, pid)
	}
	syncsBefore, extractsBefore := benchCount(procs, home)

	g.write("pkg/p0/p.go", "package p0\n\nfunc F0() int { return 100 }\n")
	g.commit("second")
	time.Sleep(4 * time.Second) // the 750 ms debounce, the sync, and slack

	var cpu int64
	for _, pid := range pids {
		cpu += procCPU(t, pid) - before[pid]
	}
	syncs, extracts := benchCount(procs, home)
	readies := make([]string, n)
	for i, p := range procs {
		readies[i] = p.ready.Round(time.Millisecond).String()
	}
	t.Logf("mode=%s sessions=%d processes=%d pss=%.1fMiB anon=%.1fMiB pss_per_session=%.1fMiB ready=[%s] commit: syncs=%d extractions=%d cpu=%dms",
		mode, n, len(pids), float64(pss)/(1<<20), float64(anon)/(1<<20), float64(pss)/float64(n)/(1<<20), strings.Join(readies, " "),
		syncs-syncsBefore, extracts-extractsBefore, cpu*10)
}

// benchHandshake initializes the MCP session and waits for tools/list.
func benchHandshake(t *testing.T, p *benchProc) {
	t.Helper()
	send := func(v map[string]any) {
		b, _ := json.Marshal(v)
		if _, err := p.stdin.Write(append(b, '\n')); err != nil {
			t.Fatalf("write: %v\n%s", err, p.log())
		}
	}
	recv := func(id int) {
		for {
			line, err := p.out.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read: %v\n%s", err, p.log())
			}
			var m struct {
				ID    *int            `json:"id"`
				Error json.RawMessage `json:"error"`
			}
			if json.Unmarshal(line, &m) == nil && m.ID != nil && *m.ID == id {
				if m.Error != nil {
					t.Fatalf("response %d: %s", id, m.Error)
				}
				return
			}
		}
	}
	send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "bench", "version": "0"}}})
	recv(1)
	send(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"})
	send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/list"})
	recv(2)
}

// benchPIDs is the session processes and, for shims, the daemon.
func benchPIDs(t *testing.T, procs []*benchProc, home string) []int {
	var pids []int
	for _, p := range procs {
		pids = append(pids, p.cmd.Process.Pid)
	}
	if b, err := os.ReadFile(filepath.Join(home, "run", "codeboard", "daemon.pid")); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
			pids = append(pids, pid)
			t.Cleanup(func() {
				if pr, err := os.FindProcess(pid); err == nil {
					_ = pr.Kill()
				}
			})
		}
	}
	return pids
}

// benchCount counts sync attempts and extractions in the logs of every
// process: the sessions' stderr and the daemon's log file.
func benchCount(procs []*benchProc, home string) (syncs, extracts int) {
	var logs []string
	for _, p := range procs {
		logs = append(logs, p.log())
	}
	if b, err := os.ReadFile(filepath.Join(home, "cache", "codeboard", "daemon.log")); err == nil {
		logs = append(logs, string(b))
	}
	for _, l := range logs {
		for line := range strings.Lines(l) {
			switch {
			case strings.Contains(line, "msg=sync "), strings.Contains(line, `msg="sync failed"`):
				syncs++
			case strings.Contains(line, "msg=extracted "):
				extracts++
			}
		}
	}
	return syncs, extracts
}

// procMem is the process's proportional set size and its private
// anonymous memory, in bytes (Linux smaps_rollup).
func procMem(t *testing.T, pid int) (pss, anon int64) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	if err != nil {
		t.Skipf("no /proc smaps_rollup: %v", err)
	}
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		kb, _ := strconv.ParseInt(f[1], 10, 64)
		switch f[0] {
		case "Pss:":
			pss = kb << 10
		case "Anonymous:":
			anon = kb << 10
		}
	}
	return pss, anon
}

// procCPU is the process's user and system time in clock ticks (1/100 s).
func procCPU(t *testing.T, pid int) int64 {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Skipf("no /proc: %v", err)
	}
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+2:]))
	ut, _ := strconv.ParseInt(f[11], 10, 64)
	st, _ := strconv.ParseInt(f[12], 10, 64)
	return ut + st
}
