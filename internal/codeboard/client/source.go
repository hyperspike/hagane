package client

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"unicode/utf8"

	"connectrpc.com/connect/v2"
	"github.com/go-git/go-git/v5/plumbing/format/gitignore"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
)

// Source upload (docs/decisions/source-on-server.md, step 3). In scopes
// whose mode is full, a sync reads each extracted file from the commit,
// redacts credentials (secrets.Redact, which keeps lines and offsets),
// records the SHA-256 of the result on the file node (attrs.blob), uploads
// the files the server lacks, then ingests as before.

// Upload limits, matching the server's (internal/sourcestore).
const (
	maxBlobBytes   = 1 << 20
	maxPutBytes    = 16 << 20
	maxHashesBatch = 10000
)

// SourceOptions are the developer's own limits: a scope can never make a
// client send what these refuse.
type SourceOptions struct {
	// Disabled: CODEBOARD_CLIENT_SOURCE=off, or "source = off" in the
	// repository's .codeboard/config.
	Disabled bool
	// Ignore matches .codeboard/source-ignore (gitignore syntax).
	Ignore gitignore.Matcher
}

// LoadSourceOptions reads the environment and the repository at root.
func LoadSourceOptions(root string) SourceOptions { return LoadSourceOptionsFrom(root, os.Getenv) }

// LoadSourceOptionsFrom is LoadSourceOptions reading settings through
// getenv.
func LoadSourceOptionsFrom(root string, getenv Getenv) SourceOptions {
	var o SourceOptions
	if strings.EqualFold(strings.TrimSpace(getenv("CODEBOARD_CLIENT_SOURCE")), "off") {
		o.Disabled = true
	}
	// Read inside the repository only (os.Root): a symlinked .codeboard
	// cannot point elsewhere.
	r, err := os.OpenRoot(root)
	if err != nil {
		return o
	}
	defer func() { _ = r.Close() }()
	if f, err := r.Open(".codeboard/config"); err == nil {
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			k, v, ok := strings.Cut(sc.Text(), "=")
			if ok && strings.TrimSpace(k) == "source" && strings.EqualFold(strings.TrimSpace(v), "off") {
				o.Disabled = true
			}
		}
		_ = f.Close()
	}
	if f, err := r.Open(".codeboard/source-ignore"); err == nil {
		var ps []gitignore.Pattern
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line != "" && !strings.HasPrefix(line, "#") {
				ps = append(ps, gitignore.ParsePattern(line, nil))
			}
		}
		_ = f.Close()
		o.Ignore = gitignore.NewMatcher(ps)
	}
	return o
}

func (o SourceOptions) ignored(path string) bool {
	return o.Ignore != nil && o.Ignore.Match(strings.Split(path, "/"), false)
}

// textRuleVersion changes whenever isText does, so cached hashes of files
// that are no longer uploaded are dropped. 2: NUL bytes make a file binary.
const textRuleVersion = 2

// isText reports whether b is uploaded as source: UTF-8 without NUL bytes.
// Go accepts U+0000 as UTF-8 but PostgreSQL text cannot hold it, and git
// treats a file with one as binary too. sourcestore applies the same rule.
func isText(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// blobRef caches one file's redacted hash under its git blob id, so an
// unchanged file is not read or redacted again.
type blobRef struct {
	SHA string `json:"sha"`
}

// sourcePlan is what a sync uploads: every file's hash, and how to
// produce the content of any of them.
type sourcePlan struct {
	hashes  map[string]string // path -> hex SHA-256 of the redacted file
	content func(path string) ([]byte, error)
}

// blobIDs is implemented by the commit tree file system.
type blobIDs interface {
	BlobID(name string) (string, bool)
}

// planSource decides the scope's mode, and in full mode sets attrs.blob on
// each eligible file node and returns the plan. A server without source
// storage, or any refusal, means no plan: the sync goes on without source.
func (s *Syncer) planSource(ctx context.Context, fsys fs.FS, files []codegraph.File, st *State) *sourcePlan {
	if s.Source.Disabled {
		return nil
	}
	mode, _, err := s.API.SourcePolicy(ctx, s.Scope)
	if err != nil {
		var ae *APIError
		if !errors.As(err, &ae) || ae.Code != connect.CodeUnimplemented {
			s.logger().Warn("source policy unavailable; syncing without source", "err", err)
		}
		return nil
	}
	if mode != "full" {
		return nil
	}
	ids, _ := fsys.(blobIDs)
	key := func(gitID string) string {
		return fmt.Sprintf("%d:%d:%s", secrets.RedactionVersion, textRuleVersion, gitID)
	}
	cache := st.Blobs
	next := map[string]blobRef{}
	plan := &sourcePlan{hashes: map[string]string{}}
	read := func(path string) ([]byte, bool) {
		b, err := fs.ReadFile(fsys, path)
		if err != nil || len(b) > maxBlobBytes || !isText(b) {
			return nil, false
		}
		red, _ := secrets.Redact(string(b))
		return []byte(red), true
	}
	for i := range files {
		f := &files[i]
		if s.Source.ignored(f.Path) {
			continue
		}
		var sha string
		gitID, haveID := "", false
		if ids != nil {
			gitID, haveID = ids.BlobID(f.Path)
		}
		if ref, ok := cache[key(gitID)]; haveID && ok {
			sha = ref.SHA
		} else {
			b, ok := read(f.Path)
			if !ok {
				continue // binary, too large, or unreadable
			}
			sum := sha256.Sum256(b)
			sha = hex.EncodeToString(sum[:])
		}
		if haveID {
			next[key(gitID)] = blobRef{SHA: sha}
		}
		for j := range f.Nodes {
			if n := &f.Nodes[j]; n.Kind == "file" && n.Key == f.Path {
				if n.Attrs == nil {
					n.Attrs = map[string]any{}
				}
				n.Attrs["blob"] = sha
			}
		}
		plan.hashes[f.Path] = sha
	}
	st.Blobs = next
	plan.content = func(path string) ([]byte, error) {
		b, ok := read(path)
		if !ok {
			return nil, fmt.Errorf("%s is no longer readable text", path)
		}
		return b, nil
	}
	return plan
}

// uploadSource sends the files the server does not hold. Failures are
// logged, not returned: the graph is still ingested, and the next sync
// asks again for every hash.
func (s *Syncer) uploadSource(ctx context.Context, plan *sourcePlan) (uploaded int) {
	if plan == nil || len(plan.hashes) == 0 {
		return 0
	}
	byHash := map[string]string{}
	var all [][]byte
	for path, sha := range plan.hashes {
		if _, seen := byHash[sha]; seen {
			continue
		}
		byHash[sha] = path
		h, _ := hex.DecodeString(sha)
		all = append(all, h)
	}
	var missing [][]byte
	for lo := 0; lo < len(all); lo += maxHashesBatch {
		m, err := s.API.MissingBlobs(ctx, s.Scope, all[lo:min(lo+maxHashesBatch, len(all))])
		if err != nil {
			s.logger().Warn("source upload skipped", "err", err)
			return 0
		}
		missing = append(missing, m...)
	}
	var batch [][]byte
	size := 0
	flush := func() bool {
		if len(batch) == 0 {
			return true
		}
		if _, err := s.API.PutBlobs(ctx, s.Scope, batch); err != nil {
			s.logger().Warn("source upload failed", "files", len(batch), "err", err)
			return false
		}
		uploaded += len(batch)
		batch, size = nil, 0
		return true
	}
	for _, h := range missing {
		path := byHash[hex.EncodeToString(h)]
		b, err := plan.content(path)
		if err != nil {
			s.logger().Warn("source upload skipped a file", "path", path, "err", err)
			continue
		}
		if size+len(b) > maxPutBytes && !flush() {
			return uploaded
		}
		batch = append(batch, b)
		size += len(b)
	}
	flush()
	return uploaded
}
