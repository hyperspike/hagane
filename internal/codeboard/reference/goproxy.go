package reference

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

// Limits on what the worker downloads and reads from one archive.
const (
	// MaxArchiveBytes bounds a downloaded archive and the total size of the
	// files in it.
	MaxArchiveBytes = 100 << 20
	// MaxArchiveFiles bounds the entries of one archive.
	MaxArchiveFiles = 50_000
	// maxMetaBytes bounds small responses: checksum database lookups and
	// tiles.
	maxMetaBytes = 1 << 20
)

// ErrTooLarge is an archive or response over its limit.
var ErrTooLarge = errors.New("reference: over the size limit")

// ErrNotFound is a module version the registry does not have.
var ErrNotFound = errors.New("reference: not found in the registry")

// httpGetter fetches registry URLs with a size limit.
type httpGetter struct {
	client *http.Client
}

func newGetter(c *http.Client) httpGetter {
	if c == nil {
		c = &http.Client{Timeout: 2 * time.Minute}
	}
	return httpGetter{client: c}
}

func (g httpGetter) get(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "codeboard-reference")
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return nil, fmt.Errorf("%w: %s", ErrNotFound, url)
	case resp.StatusCode != http.StatusOK:
		return nil, fmt.Errorf("reference: %s: %s", url, resp.Status)
	case resp.ContentLength > limit:
		return nil, fmt.Errorf("%w: %s is %d bytes", ErrTooLarge, url, resp.ContentLength)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: %s", ErrTooLarge, url)
	}
	return b, nil
}

// GoProxy reads modules from a Go module proxy (GOPROXY protocol).
type GoProxy struct {
	base string
	http httpGetter
}

// NewGoProxy is a proxy client for base (https://proxy.golang.org or a
// mirror). A nil client uses a default with a two-minute timeout.
func NewGoProxy(base string, c *http.Client) *GoProxy {
	return &GoProxy{base: base, http: newGetter(c)}
}

// CheckModuleVersion rejects module paths and versions the go command
// would not fetch: an invalid path, or a version that is not canonical
// semver (pseudo-versions included).
func CheckModuleVersion(path, version string) error {
	if err := module.Check(path, version); err != nil {
		return err
	}
	if semver.Canonical(version) != version && !module.IsPseudoVersion(version) {
		return fmt.Errorf("reference: %s@%s: version is not canonical", path, version)
	}
	return nil
}

// Zip downloads path@version's module zip, at most MaxArchiveBytes.
func (p *GoProxy) Zip(ctx context.Context, path, version string) ([]byte, error) {
	if err := CheckModuleVersion(path, version); err != nil {
		return nil, err
	}
	ep, err := module.EscapePath(path)
	if err != nil {
		return nil, err
	}
	ev, err := module.EscapeVersion(version)
	if err != nil {
		return nil, err
	}
	return p.http.get(ctx, p.base+"/"+ep+"/@v/"+ev+".zip", MaxArchiveBytes)
}
