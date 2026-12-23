// Package importer brings repos over from other forges
// (docs/design/importers.md). Each forge has a client in a package below;
// git comes through gitdb, so Hagane never handles a pack.
package importer

import (
	"context"
	"errors"
	"time"
)

// Git is what the importer asks of gitdb (internal/gitdb). Repos are by
// gitdb's id. gitdb asks Hagane whether the repo is being imported
// (internal/authz) before it does any of this.
type Git interface {
	// ImportCreate makes the empty repo that a Hagane repo, id, is
	// imported into, or finds the one an earlier try made. It is named for
	// id until ImportName.
	ImportCreate(ctx context.Context, id, org string) (int64, error)
	// ImportName gives it its name in its org. Again is no error.
	ImportName(ctx context.Context, repo int64, name string) error
	// ImportFetch fetches a repo's history from another server, and
	// commits it at once or not at all.
	ImportFetch(ctx context.Context, repo int64, f Fetch) (Fetched, error)
	// ImportScan says how the secret scan of what was fetched stands.
	ImportScan(ctx context.Context, repo int64) (Scan, error)
	// ImportFiles lists the Git LFS files the history names, each once,
	// and says whether that is all. ErrBusy means to ask again later.
	ImportFiles(ctx context.Context, repo int64) (files []File, all bool, err error)
}

// ErrBusy says gitdb has too much of this work now.
var ErrBusy = errors.New("gitdb is busy")

// File is a Git LFS file that a pointer names.
type File struct {
	OID  string // its SHA-256, in hex
	Size int64
	Path string // one it has, or had
}

// Fetch is one fetch.
type Fetch struct {
	URL string
	// Username and SecretRef are the credential: a reference gitdb reads
	// itself, "path#field". No SecretRef means none.
	Username, SecretRef string
	// Refspecs are "+src:dst", at most 32. A fetch brings about 20,000
	// refs at most, so a repo with more is fetched in parts, by prefix.
	Refspecs []string
	// Prune deletes the refs the source no longer has, when syncing.
	Prune   bool
	Timeout time.Duration
}

// Fetched is what a fetch did.
type Fetched struct {
	Generation int64
	// Changed counts the refs that changed.
	Changed int
}

// Scan is how the secret scan of an import stands.
type Scan struct {
	// Done says every scan has finished. Until then the repo stays closed.
	Done bool
	// Error is why a scan that is being tried again failed last.
	Error string
	// LiveTokens counts gitdb's own tokens in the history that still work.
	// The repo stays closed until it is 0.
	LiveTokens int64
	Findings   int64
	Rules      []ScanRule
}

// ScanRule counts one rule's findings.
type ScanRule struct {
	Rule, Category string
	Findings       int64
}
