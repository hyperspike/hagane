package hags

// hags issue evidence verify and hags pr evidence verify (A3,
// docs/design/evidence.md decision 14): a signed version checked here, not
// by asking Hagane. The bundle's DSSE signature is checked against the
// published keys (/.well-known/hagane/attestation-keys.pem) or a key file,
// its statement's subject against the content as downloaded (a link's,
// its URL), and its predicate against the repository, issue, evidence,
// version and commit asked about.

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	hagane "github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/attest"
)

func (c *cmd) evidenceVerify(kind, name string, args []string) error {
	fs := c.flags(name, true, true)
	version := fs.Int("version", 0, "this version (default: the latest)")
	keyFile := fs.String("key", "", "verify with this PEM public key (or keys), not the ones Hagane publishes")
	bundleFile := fs.String("bundle", "", "check this saved bundle, not the one Hagane serves")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	n, ref, err := evidenceArgs(pos, true)
	if err != nil {
		return err
	}
	p, err := c.evidencePath(kind, n, ref)
	if err != nil {
		return err
	}
	var d hagane.IssueArtifactDetail
	if err := c.do(http.MethodGet, p, url.Values{"limit": {"1"}}, nil, &d); err != nil {
		return err
	}
	v := *version
	if v == 0 {
		v = d.Artifact.Version
	}
	vp := p + "/versions/" + strconv.Itoa(v)
	var ver hagane.IssueArtifactVersion
	if err := c.do(http.MethodGet, vp, nil, nil, &ver); err != nil {
		return err
	}
	var bundle []byte
	if *bundleFile != "" {
		if bundle, err = c.readFile(*bundleFile); err != nil {
			return err
		}
	} else {
		var apiErr *APIError
		if _, bundle, err = c.raw(http.MethodGet, vp+"/signature", nil, nil, c.Getenv("HAGANE_TOKEN")); errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return fmt.Errorf("%s version %d isn't signed (%s)", d.Artifact.Name, v, ver.Signature.State)
		} else if err != nil {
			return err
		}
	}
	var content []byte
	if ver.Type == hagane.ArtifactLink {
		content = []byte(deref(ver.Url))
	} else if _, content, err = c.raw(http.MethodGet, vp+"/content", nil, nil, c.Getenv("HAGANE_TOKEN")); err != nil {
		return err
	}
	keys, from, err := c.verifyKeys(*keyFile)
	if err != nil {
		return err
	}
	st, keyID, err := attest.Verify(bundle, attest.ByID(keys))
	if err != nil {
		return fmt.Errorf("%s version %d: the signature doesn't verify with %s: %w", d.Artifact.Name, v, from, err)
	}
	want := attest.EvidenceWant{Content: content, Owner: c.owner, Name: c.name, Issue: n, Artifact: int64(d.Artifact.Number),
		Version: int64(v), Commit: deref(ver.CommitOid)}
	pred, err := attest.CheckEvidence(st, want)
	if err != nil {
		return fmt.Errorf("%s version %d: signed, but not this: %w", d.Artifact.Name, v, err)
	}
	if c.json {
		return c.printJSON(map[string]any{"verified": true, "key_id": keyID, "statement": st, "predicate": pred})
	}
	fmt.Fprintf(c.Stdout, "Verified: %s version %d, signed by %s with key %s (%s)\n", d.Artifact.Name, v, pred.Instance, keyID, from)
	fmt.Fprintf(c.Stdout, "  subject %s %s\n", st.Subject[0].Name, "sha256:"+st.Subject[0].Digest["sha256"])
	if pred.Writer != nil {
		w := pred.Writer.Login + " (" + pred.Writer.Kind + ")"
		if pred.OnBehalfOf != nil {
			w += " on behalf of " + pred.OnBehalfOf.Login
		}
		fmt.Fprintf(c.Stdout, "  written by %s at %s\n", w, pred.Version.CreatedAt.UTC().Format("2006-01-02 15:04:05Z"))
	}
	var from2 []string
	if pred.Run != nil {
		r := "run " + strconv.FormatInt(pred.Run.Number, 10)
		if pred.Run.Workflow != "" {
			r += " (" + pred.Run.Workflow + ")"
		}
		from2 = append(from2, r)
	}
	if pred.Job != nil {
		from2 = append(from2, "job "+pred.Job.Name)
	}
	if pred.AgentTask != nil {
		from2 = append(from2, "agent task "+strconv.FormatInt(pred.AgentTask.Number, 10))
	}
	if len(from2) > 0 {
		fmt.Fprintf(c.Stdout, "  from %s\n", strings.Join(from2, ", "))
	}
	if pred.Commit != "" {
		fmt.Fprintf(c.Stdout, "  about commit %s\n", pred.Commit)
	}
	return nil
}

// verifyKeys are file's keys, or else those Hagane publishes now, and what
// they are for a person to read.
func (c *cmd) verifyKeys(file string) ([]attest.PublishedKey, string, error) {
	if file != "" {
		b, err := c.readFile(file)
		if err != nil {
			return nil, "", err
		}
		keys, err := attest.ParsePublicPEMs(b)
		if err != nil {
			return nil, "", fmt.Errorf("%s: %w", file, err)
		}
		return keys, file, nil
	}
	base, err := c.base()
	if err != nil {
		return nil, "", err
	}
	hc, err := c.http()
	if err != nil {
		return nil, "", err
	}
	u := base + "/.well-known/hagane/attestation-keys.pem"
	req, err := http.NewRequestWithContext(c.ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, "", err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%s: %s", u, resp.Status)
	}
	keys, err := attest.ParsePublicPEMs(b)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", u, err)
	}
	return keys, "the published keys", nil
}

// readFile is a file named on the command line, from the caller's
// directory.
func (c *cmd) readFile(name string) ([]byte, error) {
	p := name
	if !filepath.IsAbs(p) {
		p = filepath.Join(c.Dir, p)
	}
	return os.ReadFile(p) //nolint:gosec // G304: the user's own file, named on their command line
}
