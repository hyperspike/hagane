package server

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// Each format's half of the dependency proxy (package_proxy.go): where
// its documents and files are upstream, how a document is read, the
// hashes it gives, and how it's served from here.

// --- npm ---

// npmUpstreamName is a name npm's registries take, legacy capitals
// included: [@scope/]name.
var npmUpstreamName = regexp.MustCompile(`^(?:@[A-Za-z0-9~-][A-Za-z0-9._~-]*/)?[A-Za-z0-9~-][A-Za-z0-9._~-]*$`)

// npmPull is the upstream that may serve name, or errNpmNoPackage. The
// org's own scope never goes upstream, here and in Postgres.
func (q *npmRequest) npmPull(name string) (*pkgPull, error) {
	if len(name) > 214 || !npmUpstreamName.MatchString(name) || strings.HasPrefix(strings.ToLower(name), "@"+strings.ToLower(q.org)+"/") {
		return nil, errNpmNoPackage
	}
	x, err := q.s.pkgUpstream(q.r, q.p, q.cred, q.org, pkgNpm, name)
	if errors.Is(err, errNoUpstream) {
		return nil, errNpmNoPackage
	}
	return x, err
}

// npmDoc is the upstream's packument of the name, full or abbreviated.
func (x *pkgPull) npmDoc(abbreviated bool) (proxyDoc, error) {
	kind, accept := "full", "application/json"
	if abbreviated {
		kind, accept = "abbreviated", npmAbbreviated+"; q=1.0, application/json; q=0.8"
	}
	raw := "/" + x.name
	if scope, short, ok := strings.Cut(x.name, "/"); ok {
		raw = "/" + scope + "%2f" + short
	}
	return x.doc(kind, "/"+x.name, raw, accept, func(b []byte, _ string, _ *url.URL) ([]byte, error) {
		var d struct {
			Name     string                     `json:"name"`
			Versions map[string]json.RawMessage `json:"versions"`
		}
		if err := json.Unmarshal(b, &d); err != nil {
			return nil, err
		}
		if d.Name != x.name {
			return nil, fmt.Errorf("a packument of %q, not %q", d.Name, x.name)
		}
		return b, nil
	})
}

// npmDist is a version's dist, as the upstream gave it.
type npmDist struct {
	Tarball   string `json:"tarball"`
	Integrity string `json:"integrity"`
	Shasum    string `json:"shasum"`
}

// npmTarballName is the filename a tarball's address ends in.
func npmTarballName(tarball string) string {
	u, err := url.Parse(tarball)
	if err != nil {
		return ""
	}
	return path.Base(u.Path)
}

// upstream answers a read of a packument this org doesn't have here,
// from an upstream: its tarballs' addresses are Hagane's, and their
// hashes the upstream's.
func (q *npmRequest) upstream(name string, abbreviated bool) error {
	x, err := q.npmPull(name)
	if err != nil {
		return err
	}
	doc, err := x.npmDoc(abbreviated)
	if errors.Is(err, errNoUpstream) {
		return errNpmNoPackage
	}
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(doc.body))
	dec.UseNumber()
	var m map[string]any
	if err := dec.Decode(&m); err != nil {
		return err
	}
	versions, _ := m["versions"].(map[string]any)
	for _, v := range versions {
		vm, _ := v.(map[string]any)
		dist, _ := vm["dist"].(map[string]any)
		if tb, ok := dist["tarball"].(string); ok {
			if f := npmTarballName(tb); f != "" && f != "." && f != "/" {
				dist["tarball"] = q.s.baseURL + PackagesPrefix + url.PathEscape(q.org) + "/npm/" + name + "/-/" + url.PathEscape(f)
			}
		}
	}
	delete(m, "_attachments")
	out, err := json.Marshal(m)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(out)
	etag := `"` + hex.EncodeToString(sum[:16]) + `"`
	h := q.w.Header()
	h.Set("ETag", etag)
	h.Set("Vary", "Accept, Authorization")
	h.Set("Cache-Control", "no-store")
	if etagMatches(q.r.Header.Get("If-None-Match"), etag) {
		q.w.WriteHeader(http.StatusNotModified)
		return nil
	}
	h.Set("Content-Type", "application/json")
	if abbreviated {
		h.Set("Content-Type", npmAbbreviated)
	}
	q.w.WriteHeader(http.StatusOK)
	if q.r.Method != http.MethodHead {
		_, err = q.w.Write(out)
	}
	return err
}

// upstreamTarball answers a tarball this org doesn't have here, from the
// upstream whose packument names it, checked against the packument's
// integrity (sha512) or, for old versions with none, its shasum (sha1).
func (q *npmRequest) upstreamTarball(name, filename string) error {
	x, err := q.npmPull(name)
	if err != nil {
		return err
	}
	f, err := x.file(filename, func() (fileSource, error) {
		doc, err := x.npmDoc(true)
		if err != nil {
			return fileSource{}, err
		}
		var d struct {
			Versions map[string]struct {
				Dist npmDist `json:"dist"`
			} `json:"versions"`
		}
		if err := json.Unmarshal(doc.body, &d); err != nil {
			return fileSource{}, err
		}
		for _, v := range d.Versions {
			if npmTarballName(v.Dist.Tarball) != filename {
				continue
			}
			base, err := url.Parse(doc.baseURL)
			if err != nil {
				return fileSource{}, err
			}
			u, err := base.Parse(v.Dist.Tarball)
			if err != nil {
				return fileSource{}, err
			}
			src := fileSource{url: u}
			for _, sri := range strings.Fields(v.Dist.Integrity) {
				if b64, ok := strings.CutPrefix(sri, "sha512-"); ok {
					if raw, err := base64.StdEncoding.DecodeString(b64); err == nil && len(raw) == 64 {
						src.sha512 = hex.EncodeToString(raw)
					}
				}
			}
			if s := strings.ToLower(v.Dist.Shasum); sha1Hex.MatchString(s) {
				src.sha1 = s
			}
			return src, nil
		}
		return fileSource{}, errNoUpstream
	})
	if errors.Is(err, errNoUpstream) {
		return npmErr(http.StatusNotFound, "No such tarball.")
	}
	if err != nil {
		return err
	}
	return x.serveFile(q.w, f, filename, "application/octet-stream")
}

var (
	sha1Hex   = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Hex = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// --- PyPI ---

// pypiUpDoc is an upstream's project page as Hagane keeps it, whether it
// came as PEP 691 JSON or PEP 503 HTML: its files with their absolute
// addresses and sha256s. A file the upstream gives no sha256 for isn't
// listed, as the proxy wouldn't serve it.
type pypiUpDoc struct {
	Versions []string     `json:"versions"`
	Files    []pypiUpFile `json:"files"`
}

type pypiUpFile struct {
	Filename       string `json:"filename"`
	URL            string `json:"url"`
	SHA256         string `json:"sha256"`
	Size           int64  `json:"size"` // -1 when it isn't known
	UploadTime     string `json:"upload_time,omitempty"`
	RequiresPython string `json:"requires_python,omitempty"`
	Yanked         bool   `json:"yanked,omitempty"`
	Reason         string `json:"reason,omitempty"`
	Metadata       string `json:"metadata,omitempty"` // its core metadata's sha256 (PEP 658)
}

// pypiFileName says whether a filename an upstream lists may be served
// under files/{name}/ here.
func pypiFileName(f string) bool {
	return f != "" && len(f) <= 255 && f != "." && f != ".." && !strings.ContainsAny(f, "/\\\x00") && !strings.HasPrefix(f, ".") &&
		!strings.HasSuffix(f, ".metadata")
}

// pypiFileVersion is the version a filename of the project names.
func pypiFileVersion(f string) string {
	if m := pypiWheel.FindStringSubmatch(f); m != nil {
		return m[2]
	}
	for _, ext := range []string{".tar.gz", ".tar.bz2", ".tgz", ".zip", ".tar.xz"} {
		if base, ok := strings.CutSuffix(f, ext); ok {
			if i := strings.LastIndex(base, "-"); i > 0 {
				return base[i+1:]
			}
		}
	}
	return ""
}

// pypiPull is the upstream that may serve the normalized name, or
// errPypiNoProject.
func (q *pypiRequest) pypiPull(name string) (*pkgPull, error) {
	if !pypiName.MatchString(name) || len(name) > 200 {
		return nil, errPypiNoProject
	}
	x, err := q.s.pkgUpstream(q.r, q.p, q.cred, q.org, pkgPypi, name)
	if errors.Is(err, errNoUpstream) {
		return nil, errPypiNoProject
	}
	return x, err
}

// pypiDoc is the upstream's page of the project, as Hagane keeps it.
func (x *pkgPull) pypiDoc() (pypiUpDoc, error) {
	p := "/simple/" + x.name + "/"
	doc, err := x.doc("simple", p, p, pypiJSON+", "+pypiHTML+";q=0.2, text/html;q=0.1", func(b []byte, ct string, base *url.URL) ([]byte, error) {
		var d pypiUpDoc
		var err error
		if strings.Contains(strings.ToLower(ct), "json") {
			d, err = readPypiJSON(b, x.name, base)
		} else {
			d, err = readPypiHTML(b, base)
		}
		if err != nil {
			return nil, err
		}
		if len(d.Versions) == 0 {
			seen := map[string]bool{}
			for _, f := range d.Files {
				if v := pypiFileVersion(f.Filename); v != "" && !seen[v] {
					seen[v] = true
					d.Versions = append(d.Versions, v)
				}
			}
		}
		return json.Marshal(d)
	})
	if err != nil {
		return pypiUpDoc{}, err
	}
	var d pypiUpDoc
	return d, json.Unmarshal(doc.body, &d)
}

// pypiAbs is a link of the upstream's page as an absolute address,
// without its fragment.
func pypiAbs(base *url.URL, href string) (string, bool) {
	u, err := base.Parse(href)
	if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" {
		return "", false
	}
	u.Fragment, u.RawFragment = "", ""
	return u.String(), true
}

func readPypiJSON(b []byte, name string, base *url.URL) (pypiUpDoc, error) {
	var in struct {
		Name  string `json:"name"`
		Files []struct {
			Filename         string            `json:"filename"`
			URL              string            `json:"url"`
			Hashes           map[string]string `json:"hashes"`
			RequiresPython   string            `json:"requires-python"`
			Yanked           json.RawMessage   `json:"yanked"`
			CoreMetadata     json.RawMessage   `json:"core-metadata"`
			DistInfoMetadata json.RawMessage   `json:"dist-info-metadata"`
			Size             *int64            `json:"size"`
			UploadTime       string            `json:"upload-time"`
		} `json:"files"`
		Versions []string `json:"versions"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return pypiUpDoc{}, err
	}
	if in.Name != "" && pypiNormalize(in.Name) != name {
		return pypiUpDoc{}, fmt.Errorf("a page of %q, not %q", in.Name, name)
	}
	out := pypiUpDoc{Versions: in.Versions, Files: []pypiUpFile{}}
	for _, f := range in.Files {
		sum := strings.ToLower(f.Hashes["sha256"])
		abs, ok := pypiAbs(base, f.URL)
		if !ok || !pypiFileName(f.Filename) || !sha256Hex.MatchString(sum) {
			continue
		}
		uf := pypiUpFile{Filename: f.Filename, URL: abs, SHA256: sum, Size: -1, UploadTime: f.UploadTime, RequiresPython: f.RequiresPython}
		if f.Size != nil {
			uf.Size = *f.Size
		}
		var reason string
		var yanked bool
		if json.Unmarshal(f.Yanked, &reason) == nil {
			uf.Yanked, uf.Reason = true, reason
		} else if json.Unmarshal(f.Yanked, &yanked) == nil {
			uf.Yanked = yanked
		}
		for _, raw := range []json.RawMessage{f.CoreMetadata, f.DistInfoMetadata} {
			var h map[string]string
			if json.Unmarshal(raw, &h) == nil && sha256Hex.MatchString(strings.ToLower(h["sha256"])) {
				uf.Metadata = strings.ToLower(h["sha256"])
				break
			}
		}
		out.Files = append(out.Files, uf)
	}
	return out, nil
}

func readPypiHTML(b []byte, base *url.URL) (pypiUpDoc, error) {
	out := pypiUpDoc{Files: []pypiUpFile{}}
	z := html.NewTokenizer(bytes.NewReader(b))
	var cur *pypiUpFile
	var text strings.Builder
	for {
		switch z.Next() {
		case html.ErrorToken:
			if errors.Is(z.Err(), io.EOF) {
				return out, nil
			}
			return out, z.Err()
		case html.StartTagToken:
			t := z.Token()
			if t.DataAtom != atom.A {
				continue
			}
			f := pypiUpFile{Size: -1}
			for _, a := range t.Attr {
				switch a.Key {
				case "href":
					if u, err := base.Parse(a.Val); err == nil {
						if h, ok := strings.CutPrefix(u.Fragment, "sha256="); ok {
							f.SHA256 = strings.ToLower(h)
						}
						f.URL, _ = pypiAbs(base, a.Val)
					}
				case "data-requires-python":
					f.RequiresPython = a.Val
				case "data-yanked":
					f.Yanked, f.Reason = true, a.Val
				case "data-core-metadata", "data-dist-info-metadata":
					if h, ok := strings.CutPrefix(a.Val, "sha256="); ok && f.Metadata == "" && sha256Hex.MatchString(strings.ToLower(h)) {
						f.Metadata = strings.ToLower(h)
					}
				}
			}
			cur = &f
			text.Reset()
		case html.TextToken:
			if cur != nil {
				text.Write(z.Text())
			}
		case html.EndTagToken:
			if cur == nil {
				continue
			}
			if name, _ := z.TagName(); string(name) != "a" {
				continue
			}
			cur.Filename = strings.TrimSpace(text.String())
			if cur.URL != "" && pypiFileName(cur.Filename) && sha256Hex.MatchString(cur.SHA256) {
				out.Files = append(out.Files, *cur)
			}
			cur = nil
		}
	}
}

// upstreamProject answers a project's page this org doesn't have here,
// from an upstream: its files link to files/ here, with the upstream's
// sha256s.
func (q *pypiRequest) upstreamProject(name string) error {
	x, err := q.pypiPull(name)
	if err != nil {
		return err
	}
	d, err := x.pypiDoc()
	if errors.Is(err, errNoUpstream) {
		return errPypiNoProject
	}
	if err != nil {
		return err
	}
	files := make([]pypiListed, 0, len(d.Files))
	for _, f := range d.Files {
		files = append(files, pypiListed{version: pypiFileVersion(f.Filename), filename: f.Filename, sha256: f.SHA256, size: f.Size,
			uploaded: f.UploadTime, requires: f.RequiresPython, metadata: f.Metadata, yanked: f.Yanked, reason: f.Reason})
	}
	b, _ := json.Marshal(d)
	sum := sha256.Sum256(b)
	return q.projectPage(name, "u"+hex.EncodeToString(sum[:16]), files, d.Versions)
}

// upstreamFile answers a file, or a wheel's core metadata, that this org
// doesn't have here, from the upstream whose page lists it, checked
// against the page's sha256.
func (q *pypiRequest) upstreamFile(name, filename string) error {
	x, err := q.pypiPull(name)
	if err != nil {
		return err
	}
	f, err := x.file(filename, func() (fileSource, error) {
		d, err := x.pypiDoc()
		if err != nil {
			return fileSource{}, err
		}
		base, meta := strings.CutSuffix(filename, ".metadata")
		for _, uf := range d.Files {
			if uf.Filename != base {
				continue
			}
			addr, sum := uf.URL, uf.SHA256
			if meta {
				if uf.Metadata == "" {
					return fileSource{}, errNoUpstream
				}
				addr, sum = addr+".metadata", uf.Metadata
			}
			u, err := url.Parse(addr)
			if err != nil {
				return fileSource{}, err
			}
			return fileSource{url: u, sha256: sum}, nil
		}
		return fileSource{}, errNoUpstream
	})
	if errors.Is(err, errNoUpstream) {
		return npmErr(http.StatusNotFound, "No such file.")
	}
	if err != nil {
		return err
	}
	ct := "application/octet-stream"
	if strings.HasSuffix(filename, ".metadata") {
		ct = "text/plain; charset=utf-8"
	}
	return x.serveFile(q.w, f, filename, ct)
}

// --- Maven ---

// mavenPull is the upstream that may serve c's artifact, or
// errMavenMissing. SNAPSHOTs are never fetched: their plain names move.
func (q *mavenRequest) mavenPull(c mavenCoords) (*pkgPull, error) {
	if c.snapshot() {
		return nil, errMavenMissing
	}
	x, err := q.s.pkgUpstream(q.r, q.p, q.cred, q.org, pkgMaven, c.name())
	if errors.Is(err, errNoUpstream) {
		return nil, errMavenMissing
	}
	return x, err
}

// upstreamMetadata is an artifact's maven-metadata.xml from an upstream,
// as it gave it; its checksums are computed from it here.
func (q *mavenRequest) upstreamMetadata(c mavenCoords) ([]byte, error) {
	x, err := q.mavenPull(c)
	if err != nil {
		return nil, err
	}
	p := "/" + c.dir() + mavenMetadata
	doc, err := x.doc("metadata", p, p, "", func(b []byte, _ string, _ *url.URL) ([]byte, error) {
		var m struct {
			XMLName    xml.Name `xml:"metadata"`
			GroupID    string   `xml:"groupId"`
			ArtifactID string   `xml:"artifactId"`
		}
		if err := xml.Unmarshal(b, &m); err != nil {
			return nil, err
		}
		if m.GroupID != c.group || m.ArtifactID != c.artifact {
			return nil, fmt.Errorf("metadata of %s:%s, not %s", m.GroupID, m.ArtifactID, c.name())
		}
		return b, nil
	})
	if errors.Is(err, errNoUpstream) {
		return nil, errMavenMissing
	}
	return doc.body, err
}

// upstreamFile answers a file this org doesn't have here, or its
// checksum, from an upstream: checked against the upstream's .sha1 (or
// .sha256 where there's no .sha1). A file with neither is missing.
func (q *mavenRequest) upstreamFile(c mavenCoords) error {
	x, err := q.mavenPull(c)
	if err != nil {
		return err
	}
	p := "/" + c.dir() + c.version + "/" + c.filename
	f, err := x.file(c.version+"/"+c.filename, func() (fileSource, error) {
		ctx := q.r.Context()
		rm, u, err := x.below(ctx, p, p)
		if err != nil {
			return fileSource{}, err
		}
		cl := x.client()
		if cl == nil {
			return fileSource{}, x.unreachable(errors.New("this forge reaches no upstreams"), nil)
		}
		src := fileSource{url: u}
		for _, sum := range []string{"sha1", "sha256"} {
			su := *u
			su.Path, su.RawPath = u.Path+"."+sum, ""
			res, err := cl.DoURL(ctx, rm, "checksum", http.MethodGet, &su, nil, "")
			if err != nil {
				return fileSource{}, x.unreachable(err, nil)
			}
			b, _ := io.ReadAll(io.LimitReader(res.Body, 1024))
			_ = res.Body.Close()
			if res.StatusCode == http.StatusNotFound {
				continue
			}
			if res.StatusCode != http.StatusOK {
				return fileSource{}, x.unreachable(nil, res)
			}
			fields := strings.Fields(strings.ToLower(string(b)))
			if len(fields) == 0 {
				continue
			}
			if sum == "sha1" && sha1Hex.MatchString(fields[0]) {
				src.sha1 = fields[0]
			} else if sum == "sha256" && sha256Hex.MatchString(fields[0]) {
				src.sha256 = fields[0]
			}
			if src.sha1 != "" || src.sha256 != "" {
				return src, nil
			}
		}
		return fileSource{}, errNoUpstream
	})
	if errors.Is(err, errNoUpstream) {
		return errMavenMissing
	}
	if err != nil {
		return err
	}
	if c.sum != "" {
		defer f.drop()
		sum := map[string]string{"sha1": f.sha1, "md5": f.md5, "sha256": f.sha256, "sha512": f.sha512}[c.sum]
		q.text(http.StatusOK, sum)
		return nil
	}
	ct := "application/octet-stream"
	if mf, ok := parseMavenFile(c); ok {
		ct = mavenType(mf.ext)
	}
	return x.serveFile(q.w, f, c.filename, ct)
}
