package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// HookSettings are the Claude Code hooks InstallHooks writes.
type HookSettings struct {
	// Command runs the codeboard binary, e.g. its absolute path.
	Command string
	// Shim, when set, runs codeboard-shim: hook-guard is then "<Shim>
	// hook-guard", which the client daemon answers
	// (docs/decisions/hook-guard-daemon.md).
	Shim string
	// Strict adds --strict to hook-guard.
	Strict bool
	// Signals also adds the UserPromptSubmit hook that shows pending
	// signals (`codeboard client hook`).
	Signals bool
}

// ours reports whether a hook command is one InstallHooks manages.
func ours(command string, signals bool) bool {
	if !strings.Contains(command, "codeboard") {
		return false
	}
	return strings.Contains(command, "client hook-guard") ||
		(strings.Contains(command, "codeboard-shim") && strings.Contains(command, " hook-guard")) ||
		(signals && strings.HasSuffix(strings.TrimSpace(command), "client hook"))
}

// MergeHooks returns settings (a Claude Code settings.json, possibly
// empty) with Codeboard's hooks replaced by those h describes. Everything
// else is kept: other keys, other tools' hooks, and matcher groups that
// still hold other hooks.
func MergeHooks(settings []byte, h HookSettings) ([]byte, error) {
	doc := map[string]any{}
	if len(bytes.TrimSpace(settings)) > 0 {
		if err := json.Unmarshal(settings, &doc); err != nil {
			return nil, fmt.Errorf("settings are not a JSON object: %w", err)
		}
	}
	hooks, _ := doc["hooks"].(map[string]any)
	if hooks == nil {
		if _, present := doc["hooks"]; present {
			return nil, errors.New(`settings "hooks" is not an object`)
		}
		hooks = map[string]any{}
	}
	// Drop our earlier entries.
	for event, v := range hooks {
		groups, ok := v.([]any)
		if !ok {
			continue
		}
		var kept []any
		for _, g := range groups {
			gm, ok := g.(map[string]any)
			if !ok {
				kept = append(kept, g)
				continue
			}
			list, _ := gm["hooks"].([]any)
			var rest []any
			for _, hk := range list {
				if m, ok := hk.(map[string]any); ok {
					if c, _ := m["command"].(string); ours(c, true) {
						continue
					}
				}
				rest = append(rest, hk)
			}
			if len(rest) == 0 && len(list) > 0 {
				continue
			}
			gm["hooks"] = rest
			kept = append(kept, gm)
		}
		if len(kept) == 0 {
			delete(hooks, event)
		} else {
			hooks[event] = kept
		}
	}
	guard := h.Command + " client hook-guard"
	if h.Shim != "" {
		guard = h.Shim + " hook-guard"
	}
	if h.Strict {
		guard += " --strict"
	}
	cmd := func(c string) []any {
		return []any{map[string]any{"type": "command", "command": c, "timeout": 10}}
	}
	add := func(event string, group map[string]any) {
		list, _ := hooks[event].([]any)
		hooks[event] = append(list, group)
	}
	add("PreToolUse", map[string]any{"matcher": "Read|Glob|Grep|Bash", "hooks": cmd(guard)})
	add("SessionStart", map[string]any{"matcher": "compact", "hooks": cmd(guard)})
	if h.Signals {
		add("UserPromptSubmit", map[string]any{"hooks": cmd(h.Command + " client hook")})
	}
	doc["hooks"] = hooks
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// InstallHooks merges Codeboard's hooks into the settings file at path,
// keeping a copy of the previous file as path + ".bak". It reports whether
// the file changed.
func InstallHooks(path string, h HookSettings) (bool, error) {
	dir, name := filepath.Split(filepath.Clean(path))
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return false, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	old, err := root.ReadFile(name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	merged, err := MergeHooks(old, h)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	if bytes.Equal(old, merged) {
		return false, nil
	}
	if old != nil {
		if err := root.WriteFile(name+".bak", old, 0o600); err != nil {
			return false, err
		}
	}
	return true, root.WriteFile(name, merged, 0o600)
}

// UserSettingsPath is Claude Code's user settings file, whose hooks run in
// every repository: $CLAUDE_CONFIG_DIR/settings.json, or
// ~/.claude/settings.json.
func UserSettingsPath() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "settings.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "settings.json"), nil
}

// ReadSettings reads a settings file, or nothing if it does not exist.
func ReadSettings(path string) ([]byte, error) {
	dir, name := filepath.Split(filepath.Clean(path))
	root, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return b, err
}
