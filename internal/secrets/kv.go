package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Handoff lends gitdb a secret: it is put where gitdb reads its mirrors'
// credentials (its mirror_secrets, under mirror_secret_prefix), and only a
// reference to it is sent. Unlike a Sealer's, what is put there can be
// read back by whoever may read the store, so it stays no longer than the
// fetch that needs it.
type Handoff interface {
	// Put stores v under name, in place of what was there, and returns
	// gitdb's reference to it.
	Put(ctx context.Context, name, v string) (ref string, err error)
	// Delete removes it for good. None there is no error.
	Delete(ctx context.Context, name string) error
}

var handoffPath = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*$`)

// HandoffFromEnv is the store HAGANE_IMPORT_SECRETS names, or nil when it
// is unset:
//
//	bao          OpenBao's KV v2, at HAGANE_BAO_ADDR with Hagane's token
//	file:<dir>   JSON files under dir, for development
//
// HAGANE_IMPORT_SECRET_PREFIX is gitdb's mirror_secret_prefix, such as
// kv/gitdb-mirrors.
func HandoffFromEnv() (Handoff, error) {
	kind, dir, _ := strings.Cut(os.Getenv("HAGANE_IMPORT_SECRETS"), ":")
	if kind == "" {
		return nil, nil
	}
	prefix := strings.Trim(os.Getenv("HAGANE_IMPORT_SECRET_PREFIX"), "/")
	if !handoffPath.MatchString(prefix) {
		return nil, errors.New("HAGANE_IMPORT_SECRET_PREFIX must be gitdb's mirror_secret_prefix, such as kv/gitdb-mirrors")
	}
	switch {
	case kind == "file" && dir != "":
		return FileHandoff{Dir: dir, Prefix: prefix}, nil
	case kind == "bao" && dir == "":
		addr, file := os.Getenv("HAGANE_BAO_ADDR"), os.Getenv("HAGANE_BAO_TOKEN_FILE")
		if addr == "" || file == "" {
			return nil, errors.New("HAGANE_IMPORT_SECRETS=bao needs HAGANE_BAO_ADDR and HAGANE_BAO_TOKEN_FILE")
		}
		return NewKVHandoff(addr, prefix, FileToken(file))
	}
	return nil, errors.New("HAGANE_IMPORT_SECRETS must be bao or file:<dir>")
}

// KVHandoff is OpenBao's KV v2. Its token needs create and update on
// <mount>/data/<prefix>/* and delete on <mount>/metadata/<prefix>/*.
type KVHandoff struct {
	t           *Transit // for its calls only
	mount, path string
}

// NewKVHandoff puts secrets under prefix, whose first part is the mount.
func NewKVHandoff(addr, prefix string, token func() (string, error)) (*KVHandoff, error) {
	mount, path, ok := strings.Cut(prefix, "/")
	if !ok {
		return nil, fmt.Errorf("secrets: %q has no path under its mount", prefix)
	}
	t, err := transitFromEnv(addr, mount, "", token)
	if err != nil {
		return nil, err
	}
	return &KVHandoff{t: t, mount: mount, path: path}, nil
}

// Put implements Handoff.
func (k *KVHandoff) Put(ctx context.Context, name, v string) (string, error) {
	in := map[string]any{"data": map[string]string{"token": v}}
	if err := k.t.call(ctx, http.MethodPost, "data/"+k.path+"/"+name, in, nil); err != nil {
		return "", err
	}
	return k.mount + "/" + k.path + "/" + name + "#token", nil
}

// Delete implements Handoff: every version, not only the last.
func (k *KVHandoff) Delete(ctx context.Context, name string) error {
	err := k.t.call(ctx, http.MethodDelete, "metadata/"+k.path+"/"+name, nil, nil)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

// FileHandoff is a directory that gitdb reads too.
type FileHandoff struct{ Dir, Prefix string }

func (f FileHandoff) file(name string) string {
	return filepath.Join(f.Dir, filepath.FromSlash(f.Prefix), name)
}

// Put implements Handoff.
func (f FileHandoff) Put(_ context.Context, name, v string) (string, error) {
	b, err := json.Marshal(map[string]string{"token": v})
	if err != nil {
		return "", err
	}
	p := f.file(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		return "", err
	}
	return f.Prefix + "/" + name + "#token", nil
}

// Delete implements Handoff.
func (f FileHandoff) Delete(_ context.Context, name string) error {
	if err := os.Remove(f.file(name)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
