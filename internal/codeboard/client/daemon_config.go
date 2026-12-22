package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// DaemonConfig is the daemon's configuration file (client.json): defaults
// for sessions whose shims leave settings out, and the watch list.
type DaemonConfig struct {
	// Env holds defaults, by variable name (only defaultable ones apply).
	Env map[string]string `json:"env,omitempty"`
	// Watch is the worktrees kept in sync with no session open.
	Watch []WatchEntry `json:"watch,omitempty"`
}

// WatchEntry is one worktree on the watch list, with the settings it was
// added with (over the defaults).
type WatchEntry struct {
	Dir string            `json:"dir"`
	Env map[string]string `json:"env,omitempty"`
}

// secretVars are the settings that are credentials.
var secretVars = []string{"CODEBOARD_TOKEN", "CODEBOARD_AGENT_TOKEN", "GH_TOKEN", "GITHUB_TOKEN"}

// watchVars are what a watch entry keeps of the environment it was added
// from: the defaultable settings and the repository name. Agent and host
// session settings belong to sessions, not to a watch.
func watchVars(env map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range env {
		if slices.Contains(defaultable, k) || k == "CODEBOARD_REPO" {
			out[k] = v
		}
	}
	return out
}

func (c DaemonConfig) hasSecret() bool {
	has := func(env map[string]string) bool {
		for _, k := range secretVars {
			if env[k] != "" {
				return true
			}
		}
		return false
	}
	if has(c.Env) {
		return true
	}
	for _, w := range c.Watch {
		if has(w.Env) {
			return true
		}
	}
	return false
}

// LoadDaemonConfig reads path; a missing file is an empty configuration.
// A file holding a token must be this user's and mode 0600 (no group or
// other access), or it is refused.
func LoadDaemonConfig(path string) (DaemonConfig, error) {
	var c DaemonConfig
	b, err := os.ReadFile(path) //nolint:gosec // G304: the user's own config path (--config)
	if errors.Is(err, fs.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	if c.hasSecret() {
		fi, err := os.Stat(path)
		if err != nil {
			return c, err
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if fi.Mode().Perm()&0o077 != 0 || !ok || int(st.Uid) != os.Getuid() {
			return c, fmt.Errorf("%s holds a token, so it must be yours and mode 0600 (it is %04o)", path, fi.Mode().Perm())
		}
	}
	for i := range c.Watch {
		c.Watch[i].Dir = filepath.Clean(c.Watch[i].Dir)
	}
	return c, nil
}

// SaveDaemonConfig writes c to path, mode 0600, replacing it atomically.
func SaveDaemonConfig(path string, c DaemonConfig) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".client-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return err
	}
	if _, err := f.Write(append(b, '\n')); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
