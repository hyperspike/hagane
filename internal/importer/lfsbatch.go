package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// git-lfs's batch API, as any forge serves it at a repo's git address.
// GitHub's and GitLab's clients have their own; Gitea's and Forgejo's use
// these.

const (
	lfsJSON  = "application/vnd.git-lfs+json"
	lfsStall = 2 * time.Minute // how long a download may bring nothing
	lfsMost  = 16 << 20        // of the batch API's answer
)

// LFSBatch asks for the links of up to a hundred files of the repo whose
// git address is repo (…/name.git), as git would: user and tok as basic
// credentials.
func LFSBatch(ctx context.Context, hc *http.Client, forge, repo, user, tok string, files []LFSObject) ([]LFSLink, error) {
	b, err := json.Marshal(map[string]any{"operation": "download", "transfers": []string{"basic"}, "objects": files, "hash_algo": "sha256"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, repo+"/info/lfs/objects/batch", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", lfsJSON)
	req.Header.Set("Content-Type", lfsJSON)
	req.Header.Set("User-Agent", "hagane-importer")
	if tok != "" {
		req.SetBasicAuth(user, tok)
	}
	res, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if b, err = io.ReadAll(io.LimitReader(res.Body, lfsMost)); err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		var m struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(b, &m)
		return nil, &Error{Forge: forge, Status: res.StatusCode, Message: strings.ToValidUTF8(cutText(m.Message, 500), "")}
	}
	var out struct {
		Objects []LFSLink `json:"objects"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("reading %s's answer: %w", forge, err)
	}
	return out.Objects, nil
}

func cutText(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// LFSDownload downloads a file. The link is to the forge or its object
// store, which gets what the link says to send it, and never the token
// unless the link says so. An http link is taken only when insecure. The
// bytes are the caller's to check.
func LFSDownload(ctx context.Context, hc *http.Client, forge string, insecure bool, l LFSLink) (io.ReadCloser, error) {
	d := l.Actions.Download
	if d == nil {
		return nil, errors.New(forge + " gave no link to the file")
	}
	u, err := url.Parse(d.Href)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && !(u.Scheme == "http" && insecure) {
		return nil, errors.New(forge + "'s link to the file isn't an https address")
	}
	ctx, cancel := context.WithCancel(ctx)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.Href, nil)
	if err != nil {
		cancel()
		return nil, err
	}
	for k, v := range d.Header {
		req.Header.Set(k, v)
	}
	req.Header.Set("Accept-Encoding", "identity")
	c := *hc
	c.Timeout = 0
	stall := time.AfterFunc(lfsStall, cancel)
	res, err := c.Do(req)
	if err != nil {
		stall.Stop()
		cancel()
		if u := (*url.Error)(nil); errors.As(err, &u) { // its address is as good as a key
			return nil, fmt.Errorf("downloading a Git LFS file: %w", u.Err)
		}
		return nil, err
	}
	b := &lfsDownload{ReadCloser: res.Body, stall: stall, cancel: cancel}
	if res.StatusCode != http.StatusOK {
		_ = b.Close()
		return nil, &Error{Forge: forge, Status: res.StatusCode, Message: "for a Git LFS file"}
	}
	return b, nil
}

type lfsDownload struct {
	io.ReadCloser
	stall  *time.Timer
	cancel context.CancelFunc
}

func (d *lfsDownload) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	if n > 0 {
		d.stall.Reset(lfsStall)
	}
	return n, err
}

func (d *lfsDownload) Close() error {
	d.stall.Stop()
	d.cancel()
	return d.ReadCloser.Close()
}
