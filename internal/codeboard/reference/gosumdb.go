package reference

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"golang.org/x/mod/sumdb"
)

// GoSumDB verifies module zips against a Go checksum database, as the go
// command does: lookups are checked against the database's signed tree,
// so a proxy or mirror cannot serve other content than the database
// records for everyone.
type GoSumDB struct {
	client *sumdb.Client
	ops    *sumdbOps
}

// NewGoSumDB is a checksum database client for spec: "sum.golang.org",
// or a GOSUMDB-style "name+hash+key" with an optional URL after a space.
// state persists the latest signed tree between runs, so a database
// that forks its log is caught; nil keeps it in memory for the process.
func NewGoSumDB(spec string, state TreeState, c *http.Client) (*GoSumDB, error) {
	key, base, err := parseGoSumDB(spec)
	if err != nil {
		return nil, err
	}
	if state == nil {
		state = &memoryState{m: map[string][]byte{}}
	}
	ops := &sumdbOps{key: key, base: base, http: newGetter(c), state: state, tiles: map[string][]byte{}}
	return &GoSumDB{client: sumdb.NewClient(ops), ops: ops}, nil
}

// Name is the database's name, for marking graphs.
func (d *GoSumDB) Name() string { return strings.SplitN(d.ops.key, "+", 2)[0] }

// Hash is path@version's module zip hash ("h1:...") in the database.
func (d *GoSumDB) Hash(ctx context.Context, path, version string) (string, error) {
	d.ops.setContext(ctx)
	lines, err := d.client.Lookup(path, version)
	if serr := d.ops.securityError(); serr != nil {
		return "", serr
	}
	if err != nil {
		return "", fmt.Errorf("reference: checksum database lookup of %s@%s: %w", path, version, err)
	}
	prefix := path + " " + version + " "
	for _, l := range lines {
		if h, ok := strings.CutPrefix(l, prefix); ok {
			return h, nil
		}
	}
	return "", fmt.Errorf("reference: checksum database has no zip hash for %s@%s", path, version)
}

func parseGoSumDB(spec string) (key, base string, err error) {
	spec = strings.TrimSpace(spec)
	if spec == DefaultGoSumDB {
		return goSumDBKey, defaultGoSumDBURL, nil
	}
	key, base, _ = strings.Cut(spec, " ")
	if strings.Count(key, "+") < 2 {
		return "", "", fmt.Errorf("reference: GOSUMDB %q is not sum.golang.org or name+hash+key [url]", spec)
	}
	name := strings.SplitN(key, "+", 2)[0]
	if base = strings.TrimSpace(base); base == "" {
		base = "https://" + name
	}
	if base, err = registryURL(base); err != nil {
		return "", "", err
	}
	return key, base, nil
}

// TreeState stores the checksum database's latest signed tree.
type TreeState interface {
	// Read returns the stored value of name, or nil.
	Read(name string) ([]byte, error)
	// Swap stores new for name if the stored value is still old, else
	// returns sumdb.ErrWriteConflict.
	Swap(name string, old, new []byte) error
}

type memoryState struct {
	mu sync.Mutex
	m  map[string][]byte
}

func (s *memoryState) Read(name string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[name], nil
}

func (s *memoryState) Swap(name string, old, new []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !bytes.Equal(s.m[name], old) {
		return sumdb.ErrWriteConflict
	}
	s.m[name] = bytes.Clone(new)
	return nil
}

// sumdbOps implements sumdb.ClientOps over HTTP, with tiles cached in
// memory and the signed tree in a TreeState.
type sumdbOps struct {
	key, base string
	http      httpGetter
	state     TreeState

	mu    sync.Mutex
	ctx   context.Context
	tiles map[string][]byte
	serr  error
}

func (o *sumdbOps) setContext(ctx context.Context) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ctx, o.serr = ctx, nil
}

func (o *sumdbOps) context() context.Context {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.ctx == nil {
		return context.Background()
	}
	return o.ctx
}

func (o *sumdbOps) securityError() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.serr
}

func (o *sumdbOps) ReadRemote(path string) ([]byte, error) {
	return o.http.get(o.context(), o.base+path, maxMetaBytes)
}

func (o *sumdbOps) ReadConfig(file string) ([]byte, error) {
	if file == "key" {
		return []byte(o.key), nil
	}
	b, err := o.state.Read(file)
	if b == nil && err == nil {
		b = []byte{}
	}
	return b, err
}

func (o *sumdbOps) WriteConfig(file string, old, new []byte) error {
	if file == "key" {
		return errors.New("reference: the checksum database key is fixed")
	}
	return o.state.Swap(file, old, new)
}

func (o *sumdbOps) ReadCache(file string) ([]byte, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if b, ok := o.tiles[file]; ok {
		return b, nil
	}
	return nil, errors.New("not cached")
}

func (o *sumdbOps) WriteCache(file string, data []byte) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.tiles) > 10_000 {
		clear(o.tiles)
	}
	o.tiles[file] = bytes.Clone(data)
}

func (o *sumdbOps) Log(string) {}

// SecurityError records a verification failure (a forked log, a bad
// signature); the lookup in progress then fails with it.
func (o *sumdbOps) SecurityError(msg string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.serr = fmt.Errorf("reference: checksum database security error: %s", msg)
}
