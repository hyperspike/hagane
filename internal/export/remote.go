package export

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/blobstore"
)

// An export brought in from where it is: another Hagane's API, or the
// bucket its parts are in. The API lists the parts when the import is
// asked for, so a wrong address or a refused token is said then; the
// worker fetches them.

// Source is where an import's parts are.
type Source struct {
	Kind      string // "hagane" or "bucket"
	URL       string // the other Hagane's address, or s3://bucket/prefix
	Org       string // hagane: the org there
	ExportID  string // hagane: its export there
	Endpoint  string // bucket: an S3-compatible store's address
	Region    string
	PathStyle bool
	AccessKey string
	Secret    string // the token, or the secret key
}

// SourcePart is one part as the source lists it.
type SourcePart struct {
	N      int    `json:"n"`
	Ref    string `json:"ref,omitempty"` // bucket: its key under the prefix
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"` // "" where the source doesn't say
}

// SourceError is a source's refusal, said to whoever asked in words.
type SourceError struct{ Msg string }

func (e SourceError) Error() string { return e.Msg }

// CheckHaganeURL gives the other Hagane's address, cleaned: https, unless
// insecure (tests); no path, query or credentials.
func CheckHaganeURL(raw string, insecure bool) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		!(u.Scheme == "https" || insecure && u.Scheme == "http") {
		return "", SourceError{"The other Hagane's address is its https:// URL, such as https://hagane.example."}
	}
	return u.Scheme + "://" + u.Host + strings.TrimSuffix(u.Path, "/"), nil
}

func (s Source) partURL(n int) string {
	return s.URL + "/api/v1/orgs/" + url.PathEscape(s.Org) + "/exports/" + url.PathEscape(s.ExportID) + "/parts/" + strconv.Itoa(n)
}

// ListHagane asks the other Hagane for its export, which must be finished.
func ListHagane(ctx context.Context, hc *http.Client, s Source) ([]SourcePart, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.URL+"/api/v1/orgs/"+url.PathEscape(s.Org)+"/exports/"+url.PathEscape(s.ExportID), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Secret)
	req.Header.Set("Accept", "application/json")
	res, err := hc.Do(req)
	if err != nil {
		return nil, SourceError{"The other Hagane couldn't be reached: " + err.Error()}
	}
	defer func() { _ = res.Body.Close() }()
	if err := refused(res, "export"); err != nil {
		return nil, err
	}
	var x struct {
		State string       `json:"state"`
		Parts []SourcePart `json:"parts"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&x); err != nil {
		return nil, SourceError{"The other Hagane's answer isn't an export: is the address its own?"}
	}
	if x.State != "finished" || len(x.Parts) == 0 {
		return nil, SourceError{"That export isn't finished, or has been deleted, there."}
	}
	slices.SortFunc(x.Parts, func(a, b SourcePart) int { return a.N - b.N })
	for i, p := range x.Parts {
		if p.N != i+1 {
			return nil, SourceError{"The other Hagane lists the export's parts out of order."}
		}
	}
	return x.Parts, nil
}

// refused says why another Hagane didn't give what was asked for.
func refused(res *http.Response, what string) error {
	switch {
	case res.StatusCode == http.StatusOK:
		return nil
	case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
		return SourceError{"The other Hagane refused the token: it must be one there that may read the org's exports."}
	case res.StatusCode == http.StatusNotFound:
		return SourceError{"The other Hagane has no such " + what + ", or the token can't see it."}
	case res.StatusCode >= 500:
		return fmt.Errorf("the other Hagane answered %s", res.Status)
	}
	return SourceError{"The other Hagane answered " + res.Status + "."}
}

// OpenBucket is the bucket a source names, reached with hc.
func OpenBucket(ctx context.Context, hc *http.Client, s Source, insecure bool) (*blobstore.S3, error) {
	u, err := url.Parse(s.URL)
	if err != nil || u.Scheme != "s3" || u.Host == "" || strings.Trim(u.Path, "/") == "" {
		return nil, SourceError{"The bucket is s3://bucket/prefix, the prefix the export's own folder."}
	}
	if s.Endpoint != "" {
		e, err := url.Parse(s.Endpoint)
		if err != nil || e.Host == "" || !(e.Scheme == "https" || insecure && e.Scheme == "http") {
			return nil, SourceError{"The S3 endpoint is an https:// URL."}
		}
	}
	region := s.Region
	if region == "" {
		region = "us-east-1"
	}
	b, err := blobstore.NewS3(ctx, blobstore.S3Options{URL: s.URL, Endpoint: s.Endpoint, PathStyle: s.PathStyle,
		AccessKey: s.AccessKey, SecretKey: s.Secret, Region: region, HTTP: hc})
	if err != nil {
		return nil, SourceError{err.Error()}
	}
	return b, nil
}

// partName is how an export names its parts: <org>-<time>-NNNN.tar.
var partName = regexp.MustCompile(`-(\d{4,})\.tar$`)

// ListBucket finds the export's parts in its folder.
func ListBucket(ctx context.Context, b *blobstore.S3) ([]SourcePart, error) {
	var parts []SourcePart
	err := b.List(ctx, func(o blobstore.Object) error {
		if strings.Contains(o.Key, "/") {
			return nil // not in the folder itself
		}
		m := partName.FindStringSubmatch(path.Base(o.Key))
		if m == nil {
			return nil
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			return nil
		}
		parts = append(parts, SourcePart{N: n, Ref: o.Key, Size: o.Size})
		return nil
	})
	if err != nil {
		return nil, SourceError{"The bucket couldn't be listed: " + err.Error()}
	}
	if len(parts) == 0 {
		return nil, SourceError{"The folder has no export parts (files ending -0001.tar and on)."}
	}
	slices.SortFunc(parts, func(a, b SourcePart) int { return a.N - b.N })
	for i, p := range parts {
		if p.N != i+1 {
			return nil, SourceError{fmt.Sprintf("The folder's parts aren't 1 to %d: part %d is missing, or there's more than one export in it.", len(parts), i+1)}
		}
	}
	return parts, nil
}

// errFetch marks a fetch the source refused, which trying again won't mend.
var errFetch = errors.New("the source refused")

// open reads a part from the source.
func (s Source) open(ctx context.Context, hc *http.Client, bucket *blobstore.S3, p SourcePart) (io.ReadCloser, error) {
	if s.Kind == "bucket" {
		return bucket.Get(ctx, p.Ref)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.partURL(p.N), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.Secret)
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if err := refused(res, "part"); err != nil {
		_ = res.Body.Close()
		if se := (SourceError{}); errors.As(err, &se) {
			return nil, fmt.Errorf("%w: %s", errFetch, se.Msg)
		}
		return nil, err
	}
	return res.Body, nil
}
