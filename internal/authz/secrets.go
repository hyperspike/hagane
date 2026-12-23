package authz

import (
	"context"
	"fmt"
	"strings"

	hookv1 "github.com/hyperspike/gitdb/api/gen/gitdb/hook/v1"

	"github.com/hyperspike/hagane/internal/secretscan"
)

// A push's scan for Hagane's tokens stops after this many blobs or bytes,
// as gitdb's own scan caps a push.
const (
	maxScanBlobs = 3150
	maxScanBytes = 64 << 20
)

// leak is a Hagane token in a pushed blob.
type leak struct {
	secretscan.Finding
	path string
}

// scanSecrets refuses a push that brings a live Hagane token, every ref
// of it that the other checks passed, with no bypass: gitdb does the same
// for its own tokens, and scans for every other credential itself. A
// token that is revoked or expired is let through: it opens nothing.
func (p *Provider) scanSecrets(ctx context.Context, push *hookv1.Push, objs objects, rej []*hookv1.Rejection) ([]*hookv1.Rejection, error) {
	refused := map[string]bool{}
	for _, r := range rej {
		refused[r.GetRefName()] = true
	}
	var refs []string
	for _, u := range push.GetUpdates() {
		if !zeroOID(u.GetNewOid()) && !refused[u.GetRefName()] {
			refs = append(refs, u.GetRefName())
		}
	}
	if len(refs) == 0 {
		return rej, nil
	}
	leaks, err := scanBlobs(objs)
	if err != nil || len(leaks) == 0 {
		return rej, err
	}
	hashes := make([][]byte, len(leaks))
	for i, l := range leaks {
		hashes[i] = l.Hash[:]
	}
	live, err := p.q.LiveTokenCount(ctx, hashes)
	if err != nil || live == 0 {
		return rej, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "a live Hagane token in")
	for i, l := range leaks {
		if i == 3 {
			fmt.Fprintf(&b, " and %d more", len(leaks)-3)
			break
		}
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, " %s:%d (%s)", l.path, l.Line, l.Redacted)
	}
	b.WriteString(": remove it from your commits and revoke it (Settings > API tokens). This can't be bypassed")
	for _, ref := range refs {
		rej = append(rej, &hookv1.Rejection{RefName: ref, Message: b.String()})
	}
	return rej, nil
}

// scanBlobs scans a push's new blobs for Hagane tokens, each once.
func scanBlobs(objs objects) ([]leak, error) {
	blobs, err := objs.newBlobs()
	if err != nil {
		return nil, err
	}
	var out []leak
	seen := map[[32]byte]bool{}
	var read int64
	for i, b := range blobs {
		if i >= maxScanBlobs || read >= maxScanBytes {
			break
		}
		data, err := objs.readPrefix(b.oid, secretscan.MaxScan)
		if err != nil {
			return nil, err
		}
		read += int64(len(data))
		for _, f := range secretscan.Scan(data) {
			if !seen[f.Hash] {
				seen[f.Hash] = true
				out = append(out, leak{Finding: f, path: b.path})
			}
		}
	}
	return out, nil
}
