package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The guard nudges an agent to ask the code graph before it reads or
// searches files, as graphify's PreToolUse hooks do
// (docs/decisions/agent-hooks.md). It runs as a Claude Code hook
// (`codeboard client hook-guard`), so it reads only local files, finishes
// quickly, and fails open: any problem means it says nothing.

// Guard budget.
const (
	// GuardNudgeCap is the most nudges per session.
	GuardNudgeCap = 5
	// GuardQueryFresh: no nudges while a graph tool was used this recently.
	GuardQueryFresh = 30 * time.Minute
	// guardMarkerTTL: session markers older than this are removed.
	guardMarkerTTL  = 24 * time.Hour
	maxGuardPattern = 120
)

// Guard is one worktree's guard state, beside its signal inbox.
type Guard struct{ Dir string }

// DefaultGuard is the guard state for the worktree whose git directory is
// gitDir.
func DefaultGuard(gitDir string) (Guard, error) {
	dir, err := worktreeDir(gitDir)
	if err != nil {
		return Guard{}, err
	}
	return Guard{Dir: filepath.Join(dir, "guard")}, nil
}

// worktreeDir is the private cache directory for the worktree whose git
// directory is gitDir.
func worktreeDir(gitDir string) (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(filepath.Clean(gitDir)))
	return filepath.Join(dir, "codeboard", "sessions", hex.EncodeToString(sum[:12])), nil
}

// GraphStatus is what the client last indexed for this worktree: written
// by the indexer, read by the guard.
type GraphStatus struct {
	Ref      string    `json:"ref"`
	Commit   string    `json:"commit"`
	SyncedAt time.Time `json:"synced_at"`
	// Files are the repository paths in the graph, sorted.
	Files []string `json:"files"`
}

// SaveStatus records an index.
func (g Guard) SaveStatus(st GraphStatus) error {
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(g.Dir, ".status-*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(g.Dir, "graph.json"))
}

// Status is the last recorded sync, if any.
func (g Guard) Status() (GraphStatus, bool) {
	var st GraphStatus
	b, err := os.ReadFile(filepath.Join(g.Dir, "graph.json"))
	if err != nil || json.Unmarshal(b, &st) != nil || st.Commit == "" {
		return GraphStatus{}, false
	}
	return st, true
}

// sessionKey names a session's marker files without its id.
func sessionKey(session, agent string) string {
	sum := sha256.Sum256([]byte(session + "\x00" + agent))
	return hex.EncodeToString(sum[:12])
}

// MarkQueried records that the session used a graph tool (the local MCP
// proxy calls it), which pauses nudges for GuardQueryFresh.
func (g Guard) MarkQueried(session string) error {
	if session == "" {
		return nil
	}
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return err
	}
	p := filepath.Join(g.Dir, sessionKey(session, "")+".queried")
	now := time.Now()
	if err := os.Chtimes(p, now, now); errors.Is(err, fs.ErrNotExist) {
		return os.WriteFile(p, nil, 0o600)
	} else {
		return err
	}
}

func (g Guard) queriedSince(session string, now time.Time) bool {
	fi, err := os.Stat(filepath.Join(g.Dir, sessionKey(session, "")+".queried"))
	return err == nil && now.Sub(fi.ModTime()) < GuardQueryFresh
}

// GuardInput is the part of a PreToolUse or SessionStart payload the guard
// reads.
type GuardInput struct {
	SessionID     string          `json:"session_id"`
	AgentID       string          `json:"agent_id"`
	Cwd           string          `json:"cwd"`
	HookEventName string          `json:"hook_event_name"`
	Source        string          `json:"source"` // SessionStart: startup | resume | clear | compact
	ToolName      string          `json:"tool_name"`
	ToolInput     json.RawMessage `json:"tool_input"`
}

// ReadGuardInput parses the payload; an unreadable one yields zero values.
func ReadGuardInput(r io.Reader) GuardInput {
	var in GuardInput
	if b, err := io.ReadAll(io.LimitReader(r, 1<<20)); err == nil {
		_ = json.Unmarshal(b, &in)
	}
	return in
}

// GuardOptions configure a decision.
type GuardOptions struct {
	// Strict denies the session's first Read or Grep of a file in the graph
	// while the graph matches HEAD, instead of only nudging, and every shell
	// read (cat, sed -n, wc, ...) of such a file whose working copy is
	// unchanged from HEAD: get_graph_source serves exactly that text.
	Strict bool
	// Unchanged reports whether a repository file's working copy matches
	// HEAD (Repo.Unchanged). Nil means no file does.
	Unchanged func(rel string) bool
	// Root is the repository's working tree; Head the checked-out branch
	// and commit.
	Root string
	Head Head
	Now  time.Time
	// Status, when set, is the graph status to decide with instead of the
	// one saved in the guard directory, and InGraph whether a repository
	// file is in it (default: a scan of Status.Files). The client daemon
	// keeps both in memory (guardcache.go).
	Status  *GraphStatus
	InGraph func(rel string) bool
}

// Decide returns the hook's stdout for one tool call, or "" to let it
// proceed silently.
func (g Guard) Decide(in GuardInput, o GuardOptions) string {
	var st GraphStatus
	ok := false
	if o.Status != nil {
		st, ok = *o.Status, o.Status.Commit != ""
	} else {
		st, ok = g.Status()
	}
	if !ok || in.SessionID == "" {
		return ""
	}
	if o.Now.IsZero() {
		o.Now = time.Now()
	}
	g.sweep(o.Now)
	if in.HookEventName == "SessionStart" {
		if in.Source != "compact" {
			return ""
		}
		// The context was summarised: the agent may have lost the earlier
		// nudge, so start the budget again and remind it once.
		_ = os.Remove(g.marker(in, ".nudges"))
		_ = os.Remove(g.marker(in, ".denied"))
		return hookContext("SessionStart", graphIntro(st, o.Head)+" Prefer query_graph, find_graph_nodes and get_graph_node "+
			"over reading or searching files one by one.")
	}
	inGraph := o.InGraph
	if inGraph == nil {
		inGraph = func(rel string) bool { return slices.Contains(st.Files, rel) }
	}
	act, ok := classify(in, o.Root, inGraph)
	if !ok {
		return ""
	}
	if act.read && !inGraph(act.target) {
		return "" // not in the graph: the graph cannot help with it
	}
	fresh := st.Ref == o.Head.Ref && st.Commit == o.Head.Commit
	// A shell read of a committed file asks for text get_graph_source holds
	// verbatim, so strict mode refuses it every time, recent graph use or
	// not. The Read tool stays open for whatever the graph cannot serve.
	if o.Strict && fresh && act.read && in.ToolName == "Bash" && o.Unchanged != nil && o.Unchanged(act.target) {
		return hookDeny(shellReadRefusal(act.target))
	}
	if g.queriedSince(in.SessionID, o.Now) {
		return ""
	}
	msg := nudge(act, st, o.Head)
	if o.Strict && fresh && (in.ToolName == "Read" || in.ToolName == "Grep") && g.claimDeny(in) {
		return hookDeny(msg + " (This is asked once per session; the same call will go through next time.)")
	}
	if !g.takeNudge(in) {
		return ""
	}
	return hookContext("PreToolUse", msg)
}

func hookContext(event, msg string) string {
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": msg}})
	return string(out)
}

func hookDeny(reason string) string {
	out, _ := json.Marshal(map[string]any{"hookSpecificOutput": map[string]any{
		"hookEventName": "PreToolUse", "permissionDecision": "deny", "permissionDecisionReason": reason}})
	return string(out)
}

// shellReadRefusal says what replaces a shell read of a committed file.
func shellReadRefusal(target string) string {
	node, _ := json.Marshal(map[string]string{"key": target})
	return fmt.Sprintf("The code graph holds %s exactly as committed, so shell reads of it (cat, sed -n, head, tail, wc, awk) "+
		"are refused. get_graph_source %s returns its text, or one declaration's when key names a function or type; "+
		"find_graph_nodes {\"q\": \"<name>\"} finds a declaration's key by name; "+
		"get_graph_node %s lists its declarations with line ranges, and what uses it. "+
		"Load them with ToolSearch if they are not yet available. To read the working copy itself, use the Read tool.",
		target, node, node)
}

func (g Guard) marker(in GuardInput, ext string) string {
	return filepath.Join(g.Dir, g.markerName(in, ext))
}

func (g Guard) markerName(in GuardInput, ext string) string {
	return sessionKey(in.SessionID, in.AgentID) + ext
}

// root opens the guard directory, creating it, so markers are read and
// written only inside it.
func (g Guard) root() (*os.Root, error) {
	if err := os.MkdirAll(g.Dir, 0o700); err != nil {
		return nil, err
	}
	return os.OpenRoot(g.Dir)
}

// takeNudge counts a nudge against the session's cap.
func (g Guard) takeNudge(in GuardInput) bool {
	r, err := g.root()
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	name := g.markerName(in, ".nudges")
	if b, _ := r.ReadFile(name); len(b) >= GuardNudgeCap { // one byte per nudge
		return false
	}
	f, err := r.OpenFile(name, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	_, err = f.Write([]byte{'.'})
	return f.Close() == nil && err == nil
}

// claimDeny is true once per session: the first caller creates the marker.
func (g Guard) claimDeny(in GuardInput) bool {
	r, err := g.root()
	if err != nil {
		return false
	}
	defer func() { _ = r.Close() }()
	f, err := r.OpenFile(g.markerName(in, ".denied"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// sweep removes session markers older than guardMarkerTTL.
func (g Guard) sweep(now time.Time) {
	entries, err := os.ReadDir(g.Dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		ext := filepath.Ext(e.Name())
		if ext != ".nudges" && ext != ".denied" && ext != ".queried" {
			continue
		}
		if fi, err := e.Info(); err == nil && now.Sub(fi.ModTime()) > guardMarkerTTL {
			_ = os.Remove(filepath.Join(g.Dir, e.Name()))
		}
	}
}

// action is what a tool call is about to do.
type action struct {
	read bool
	// target is a repository-relative file for reads.
	target string
	// pattern is what a search looks for.
	pattern string
}

// classify recognises reads of repository files and code searches. known,
// when set, picks a shell read's file among its operands, which also hold
// sed scripts and option values.
func classify(in GuardInput, root string, known func(rel string) bool) (action, bool) {
	var ti struct {
		FilePath string `json:"file_path"`
		Path     string `json:"path"`
		Pattern  string `json:"pattern"`
		Command  string `json:"command"`
	}
	_ = json.Unmarshal(in.ToolInput, &ti)
	switch in.ToolName {
	case "Read":
		rel, ok := repoRel(root, in.Cwd, ti.FilePath)
		return action{read: true, target: rel}, ok
	case "Glob":
		// A glob naming one file is a read; a wildcard is a search.
		if !strings.ContainsAny(ti.Pattern, "*?[{") {
			rel, ok := repoRel(root, firstNonEmpty(ti.Path, in.Cwd), ti.Pattern)
			return action{read: true, target: rel}, ok
		}
		return action{pattern: ti.Pattern}, insideRepo(root, firstNonEmpty(ti.Path, in.Cwd))
	case "Grep":
		return action{pattern: ti.Pattern}, ti.Pattern != "" && insideRepo(root, firstNonEmpty(ti.Path, in.Cwd))
	case "Bash":
		return classifyShell(ti.Command, root, in.Cwd, known)
	}
	return action{}, false
}

var (
	searchCommands = map[string]bool{"grep": true, "egrep": true, "fgrep": true, "zgrep": true, "rg": true, "ripgrep": true,
		"ag": true, "ack": true, "find": true, "fd": true, "fdfind": true}
	readCommands = map[string]bool{"cat": true, "head": true, "tail": true, "less": true, "more": true, "bat": true,
		"batcat": true, "nl": true, "wc": true, "awk": true, "gawk": true, "mawk": true}
	commandWrappers = map[string]bool{"sudo": true, "env": true, "time": true, "nice": true, "nohup": true, "xargs": true,
		"command": true, "exec": true, "timeout": true}
)

// classifyShell finds the first search or read of a repository file in a
// shell command. Quoted text and here-document bodies are not commands.
// A read's file is its first operand that known accepts, or else its first
// operand inside the repository.
func classifyShell(cmd, root, cwd string, known func(rel string) bool) (action, bool) {
	if !insideRepo(root, cwd) {
		return action{}, false
	}
	for _, words := range shellCommands(cmd) {
		for len(words) > 0 && (commandWrappers[path.Base(words[0])] || strings.Contains(words[0], "=")) {
			words = words[1:]
			// timeout's duration, env's assignments and xargs' flags.
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || strings.Contains(words[0], "=") ||
				(len(words[0]) > 0 && words[0][0] >= '0' && words[0][0] <= '9')) {
				words = words[1:]
			}
		}
		if len(words) == 0 {
			continue
		}
		name := path.Base(words[0])
		args := words[1:]
		if name == "git" && len(args) > 0 && args[0] == "grep" {
			name, args = "grep", args[1:]
		}
		switch {
		case searchCommands[name]:
			return action{pattern: firstOperand(args)}, true
		case readCommands[name] || (name == "sed" && slices.Contains(args, "-n") && !hasInPlace(args)):
			first := ""
			for _, a := range args {
				if strings.HasPrefix(a, "-") {
					continue
				}
				rel, ok := repoRel(root, cwd, a)
				if !ok {
					continue
				}
				if known != nil && known(rel) {
					return action{read: true, target: rel}, true
				}
				if first == "" {
					first = rel
				}
			}
			if first != "" {
				return action{read: true, target: first}, true
			}
		}
	}
	return action{}, false
}

func hasInPlace(args []string) bool {
	for _, a := range args {
		if a == "-i" || strings.HasPrefix(a, "-i") || strings.HasPrefix(a, "--in-place") {
			return true
		}
	}
	return false
}

func firstOperand(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

// shellCommands splits a command line into simple commands' words,
// honouring quotes and dropping here-document bodies. It is a heuristic
// for a hint, not a shell parser.
func shellCommands(cmd string) [][]string {
	var out [][]string
	var words []string
	var cur strings.Builder
	inWord := false
	flushWord := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	flushCmd := func() {
		flushWord()
		if len(words) > 0 {
			out = append(out, words)
		}
		words = nil
	}
	var heredoc []string // terminators awaited
	lines := strings.Split(cmd, "\n")
	for li, line := range lines {
		if len(heredoc) > 0 {
			if strings.TrimSpace(line) == heredoc[0] {
				heredoc = heredoc[1:]
			}
			continue
		}
		for i := 0; i < len(line); i++ {
			c := line[i]
			switch {
			case c == '\'' || c == '"':
				end := strings.IndexByte(line[i+1:], c)
				if end < 0 {
					end = len(line) - i - 1
				}
				cur.WriteString(line[i+1 : i+1+end])
				inWord = true
				i += end + 1
			case c == '<' && strings.HasPrefix(line[i:], "<<") && !strings.HasPrefix(line[i:], "<<<"):
				// <<EOF, <<-'EOF', << "EOF": the body ends at a line
				// holding only the terminator.
				flushWord()
				j := i + 2
				for j < len(line) && (line[j] == '-' || line[j] == '~' || line[j] == ' ') {
					j++
				}
				k := j
				for k < len(line) && !strings.ContainsRune(" \t;|&<>()", rune(line[k])) {
					k++
				}
				if term := strings.Trim(line[j:k], `'"`); term != "" {
					heredoc = append(heredoc, term)
				}
				i = k - 1
			case c == ';' || c == '|' || c == '&' || c == '(' || c == ')':
				flushCmd()
			case c == ' ' || c == '\t':
				flushWord()
			case c == '#' && !inWord:
				i = len(line)
			default:
				cur.WriteByte(c)
				inWord = true
			}
		}
		if li < len(lines)-1 {
			flushCmd()
		}
	}
	flushCmd()
	return out
}

// repoRel resolves p (relative to cwd) to a slash-separated path inside
// root, or false when it lies outside or in the git directory.
func repoRel(root, cwd, p string) (string, bool) {
	if p == "" || root == "" {
		return "", false
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(firstNonEmpty(cwd, root), p)
	}
	rel, err := filepath.Rel(root, filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	rel = filepath.ToSlash(rel)
	if rel == ".git" || strings.HasPrefix(rel, ".git/") {
		return "", false
	}
	return rel, true
}

func insideRepo(root, dir string) bool {
	if root == "" {
		return false
	}
	if dir == "" {
		return true
	}
	rel, err := filepath.Rel(root, filepath.Clean(dir))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func graphIntro(st GraphStatus, head Head) string {
	s := fmt.Sprintf("Hagane's MCP tools have a code graph of this repository (%s at %s).", st.Ref, short(st.Commit))
	switch {
	case head.Ref != "" && head.Ref != st.Ref:
		s += fmt.Sprintf(" You are on %s, so it may lag this branch.", head.Ref)
	case head.Commit != "" && head.Commit != st.Commit:
		s += " HEAD has moved since, so the newest changes may be missing."
	}
	return s
}

// nudge suggests the graph tool calls that answer what the tool call was
// about to look for.
func nudge(a action, st GraphStatus, head Head) string {
	var b strings.Builder
	b.WriteString(graphIntro(st, head))
	if a.read && isMarkdownPath(a.target) {
		sec, _ := json.Marshal(map[string]string{"section": a.target + "::<heading-anchor>"})
		node, _ := json.Marshal(map[string]string{"key": a.target})
		fmt.Fprintf(&b, " Before reading all of %s, get_graph_node %s lists its sections, and doc_section %s returns just the one "+
			"you need; query_graph {\"q\": \"<your question>\"} finds the documents and code that answer a question.", a.target, node, sec)
		return b.String()
	}
	if a.read {
		node, _ := json.Marshal(map[string]string{"key": a.target})
		fmt.Fprintf(&b, " Before reading %s, get_graph_node %s lists what it declares, with line ranges, and what uses it; "+
			"query_graph {\"q\": \"<your question>\"} returns the part of the graph that answers a question within a token budget. "+
			"Read the file once the graph has pointed you at the lines you need.", a.target, node)
		return b.String()
	}
	p := a.pattern
	if r := []rune(p); len(r) > maxGuardPattern {
		p = string(r[:maxGuardPattern])
	}
	find, _ := json.Marshal(map[string]string{"q": p})
	if p == "" {
		find = []byte(`{"q": "<name>"}`)
	}
	fmt.Fprintf(&b, " Instead of searching files, find_graph_nodes %s finds declarations by name, search_graph_code finds "+
		"lines of text, each in its declaration, and query_graph {\"q\": \"<your question>\"} returns the relevant code and "+
		"how it connects, within a token budget. Text searches still suit uncommitted changes and files the graph does not cover.", find)
	return b.String()
}
