package github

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

// LFSObject is a Git LFS file, by its SHA-256.
type LFSObject struct {
	OID  string `json:"oid"`
	Size int64  `json:"size"`
}

// LFSLink is where to download a file, for a while, or why it can't be.
type LFSLink struct {
	LFSObject
	Error *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	Actions struct {
		Download *struct {
			Href   string            `json:"href"`
			Header map[string]string `json:"header"`
		} `json:"download"`
	} `json:"actions"`
}

const lfsJSON = "application/vnd.git-lfs+json"

// LFSLinks asks for the links of up to a hundred files of a repo
// (git-lfs's batch API).
func (c *Client) LFSLinks(ctx context.Context, owner, name string, files []LFSObject) ([]LFSLink, error) {
	b, err := json.Marshal(map[string]any{"operation": "download", "transfers": []string{"basic"}, "objects": files, "hash_algo": "sha256"})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		c.Host.web+"/"+url.PathEscape(owner)+"/"+url.PathEscape(name)+".git/info/lfs/objects/batch", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", lfsJSON)
	req.Header.Set("Content-Type", lfsJSON)
	req.Header.Set("User-Agent", "hagane-importer")
	if c.Auth != nil {
		tok, err := c.Auth(ctx)
		if err != nil {
			return nil, err
		}
		if tok != "" { // as git would send it
			req.SetBasicAuth("x-access-token", tok)
		}
	}
	res, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if b, err = io.ReadAll(io.LimitReader(res.Body, maxBody)); err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, c.refusal(res, b)
	}
	var out struct {
		Objects []LFSLink `json:"objects"`
	}
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, fmt.Errorf("reading GitHub's answer: %w", err)
	}
	return out.Objects, nil
}

// lfsStall is how long a download may bring nothing.
const lfsStall = 2 * time.Minute

// LFSGet downloads a file. The link is to a storage server, which gets
// what the link says to send it and never the credential. The bytes are
// the caller's to check.
func (c *Client) LFSGet(ctx context.Context, l LFSLink) (io.ReadCloser, error) {
	d := l.Actions.Download
	if d == nil {
		return nil, errors.New("GitHub gave no link to the file")
	}
	u, err := url.Parse(d.Href)
	if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && !(u.Scheme == "http" && strings.HasPrefix(c.Host.web, "http://")) {
		return nil, errors.New("GitHub's link to the file isn't an https address")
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
	// A large file takes longer than an answer may. What is bounded is how
	// long nothing comes.
	hc := *c.HTTP
	hc.Timeout = 0
	stall := time.AfterFunc(lfsStall, cancel)
	res, err := hc.Do(req)
	if err != nil {
		stall.Stop()
		cancel()
		return nil, hideQuery(err)
	}
	b := &download{ReadCloser: res.Body, stall: stall, cancel: cancel}
	if res.StatusCode != http.StatusOK {
		_ = b.Close()
		return nil, &Error{Forge: "GitHub", Status: res.StatusCode, Message: "for a Git LFS file"}
	}
	return b, nil
}

// hideQuery drops a failed request's address: it is as good as a key.
func hideQuery(err error) error {
	if u := (*url.Error)(nil); errors.As(err, &u) {
		return fmt.Errorf("downloading a Git LFS file: %w", u.Err)
	}
	return err
}

type download struct {
	io.ReadCloser
	stall  *time.Timer
	cancel context.CancelFunc
}

func (d *download) Read(p []byte) (int, error) {
	n, err := d.ReadCloser.Read(p)
	if n > 0 {
		d.stall.Reset(lfsStall)
	}
	return n, err
}

func (d *download) Close() error {
	d.stall.Stop()
	d.cancel()
	return d.ReadCloser.Close()
}
