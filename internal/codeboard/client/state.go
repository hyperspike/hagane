package client

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
)

// State is what this machine last ingested for one graph (server, scope,
// repository, branch): the commit, the extractor, and a hash of each file's
// extraction. The next sync sends only files whose hash changed.
type State struct {
	Server    string            `json:"server"`
	Scope     string            `json:"scope"`
	Repo      string            `json:"repo"`
	Ref       string            `json:"ref"`
	Head      string            `json:"head"`
	Extractor string            `json:"extractor"`
	Files     map[string]string `json:"files"`
	// Blobs caches redacted source hashes by redaction version and git
	// blob id (source.go).
	Blobs map[string]blobRef `json:"blobs,omitempty"`
}

// StateStore keeps State files under a directory, by default the user's
// cache directory (~/.cache/codeboard/state on Linux).
type StateStore struct{ Dir string }

// DefaultStateStore is the store in the user's cache directory.
func DefaultStateStore() (StateStore, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return StateStore{}, err
	}
	return StateStore{Dir: filepath.Join(dir, "codeboard", "state")}, nil
}

func (s StateStore) path(server, scope, repo, ref string) string {
	sum := sha256.Sum256([]byte(server + "\x00" + scope + "\x00" + repo + "\x00" + ref))
	return filepath.Join(s.Dir, hex.EncodeToString(sum[:12]))
}

// Lock takes an exclusive lock for one graph so that several sessions in
// the same repository never sync it concurrently. The returned function
// releases it.
func (s StateStore) Lock(server, scope, repo, ref string) (func(), error) {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(s.path(server, scope, repo, ref)+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock sync state: %w", err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}

// Load returns the stored state, or an empty one.
func (s StateStore) Load(server, scope, repo, ref string) (State, error) {
	st := State{Server: server, Scope: scope, Repo: repo, Ref: ref}
	b, err := os.ReadFile(s.path(server, scope, repo, ref) + ".json")
	if errors.Is(err, fs.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, err
	}
	var stored State
	if err := json.Unmarshal(b, &stored); err != nil || stored.Server != server || stored.Scope != scope ||
		stored.Repo != repo || stored.Ref != ref {
		// Unreadable or not ours: start over with a full extraction.
		return st, nil
	}
	return stored, nil
}

// Save writes the state atomically.
func (s StateStore) Save(st State) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	final := s.path(st.Server, st.Scope, st.Repo, st.Ref) + ".json"
	tmp, err := os.CreateTemp(s.Dir, ".state-*")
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
	return os.Rename(tmp.Name(), final)
}

// FileHashes hashes each file's extraction. Extraction is deterministic, so
// equal hashes mean the server already has that file's records.
func FileHashes(files []codegraph.File) map[string]string {
	out := make(map[string]string, len(files))
	for _, f := range files {
		b, _ := json.Marshal(f)
		sum := sha256.Sum256(b)
		out[f.Path] = hex.EncodeToString(sum[:])
	}
	return out
}
