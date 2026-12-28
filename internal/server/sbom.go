package server

import (
	"context"
	"mime"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/sbom"
)

// GetGraphSBOM is the getGraphSBOM operation: the branch's dependencies,
// as its graph found them, as CycloneDX or SPDX (docs/design/sbom.md).
func (s *Server) GetGraphSBOM(ctx context.Context, req api.GetGraphSBOMRequestObject) (api.GetGraphSBOMResponseObject, error) {
	p, r := req.Params, s.repoFrom(ctx)
	format := p.Format
	if format == "" {
		format = api.GetGraphSBOMParamsFormatCyclonedx
	}
	if !format.Valid() {
		return nil, invalid("format", "cyclonedx or spdx")
	}
	full := r.Owner + "/" + r.Name
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	var commit string
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-sbom-"+string(format), p.IfNoneMatch, func(repo GraphRepo) ([]byte, error) {
		d, err := s.graph.SBOM(ctx, repo, p.Ref)
		if err != nil {
			return nil, err
		}
		hideSBOM(hid, &d)
		d.Repo, d.URL, d.Tool, commit = full, s.baseURL+"/"+full, toolVersion(), d.Commit
		if format == api.GetGraphSBOMParamsFormatSpdx {
			return sbom.SPDX(d)
		}
		return sbom.CycloneDX(d)
	})
	if err != nil {
		return nil, err
	}
	if same {
		return api.GetGraphSBOM304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
	}
	ctype, ext := "application/vnd.cyclonedx+json", ".cdx.json"
	if format == api.GetGraphSBOMParamsFormatSpdx {
		ctype, ext = "application/spdx+json", ".spdx.json"
	}
	short := commit
	if len(short) > 12 {
		short = short[:12]
	}
	return sbomFile{body: body, etag: etag, ctype: ctype, name: r.Name + "-" + short + ext}, nil
}

// sbomFile is the document, as an attachment of its own type.
type sbomFile struct {
	body              []byte
	etag, ctype, name string
}

func (f sbomFile) VisitGetGraphSBOMResponse(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", f.ctype)
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.name}))
	h.Set("ETag", f.etag)
	h.Set("Cache-Control", cacheRevalidate)
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(f.body)
	return err
}

// toolVersion is Hagane's, as the build recorded it.
func toolVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "dev"
}

// vexMatches is the most matches a VEX lists: the advisories read's most.
const vexMatches = 500

// GetGraphVEX is the getGraphVEX operation: the advisories matching the
// branch's dependencies, with their reachability, as CycloneDX or OpenVEX
// (docs/design/sbom.md).
func (s *Server) GetGraphVEX(ctx context.Context, req api.GetGraphVEXRequestObject) (api.GetGraphVEXResponseObject, error) {
	p, r := req.Params, s.repoFrom(ctx)
	format := p.Format
	if format == "" {
		format = api.GetGraphVEXParamsFormatCyclonedx
	}
	if !format.Valid() {
		return nil, invalid("format", "cyclonedx or openvex")
	}
	full := r.Owner + "/" + r.Name
	hid, err := s.hidden(ctx)
	if err != nil {
		return nil, err
	}
	var commit string
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-vex-"+string(format), p.IfNoneMatch, func(repo GraphRepo) ([]byte, error) {
		d, err := s.graph.SBOM(ctx, repo, p.Ref)
		if err != nil {
			return nil, err
		}
		adv, err := s.graph.Advisories(ctx, repo, api.ListGraphAdvisoriesParams{Ref: p.Ref, Limit: vexMatches})
		if err != nil {
			return nil, err
		}
		if kept := hideSBOM(hid, &d); kept != nil {
			adv.Matches = slices.DeleteFunc(slices.Clone(adv.Matches), func(m api.GraphAdvisoryMatch) bool { return !kept[m.Dependency] })
		}
		d.Repo, d.URL, d.Tool, commit = full, s.baseURL+"/"+full, toolVersion(), d.Commit
		d.Vulns, d.Truncated = vexVulns(adv), adv.Truncated
		if asked := pendingAsked(adv); len(asked) > 0 {
			requested(ctx, asked)
		}
		if format == api.GetGraphVEXParamsFormatOpenvex {
			return sbom.OpenVEX(d)
		}
		return sbom.CycloneDXVEX(d)
	})
	if err != nil {
		return nil, err
	}
	if same {
		return api.GetGraphVEX304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, nil
	}
	ctype, ext := "application/vnd.cyclonedx+json", ".vex.cdx.json"
	if format == api.GetGraphVEXParamsFormatOpenvex {
		ctype, ext = "application/json", ".openvex.json"
	}
	short := commit
	if len(short) > 12 {
		short = short[:12]
	}
	return vexFile{sbomFile{body: body, etag: etag, ctype: ctype, name: r.Name + "-" + short + ext}}, nil
}

// vexVulns are the advisories' matches in the SBOM's terms.
func vexVulns(a api.GraphAdvisories) []sbom.Vuln {
	out := make([]sbom.Vuln, 0, len(a.Matches))
	for _, m := range a.Matches {
		eco, name, _ := strings.Cut(m.Dependency, ":")
		v := sbom.Vuln{ID: m.Advisory, Aliases: m.Aliases, Summary: m.Summary, Severity: m.Severity, Scores: m.Scores,
			URL: m.Url, Ecosystem: eco, Name: name, Version: m.Version, Fixed: m.Fixed, Level: string(m.Level),
			Why: m.WhyNotFurther, Uses: len(m.ReachingUses), Pending: m.Pending, Unparsed: m.Unparsed}
		out = append(out, v)
	}
	return out
}

// pendingAsked are the dependency versions a read asked the reference
// worker for.
func pendingAsked(a api.GraphAdvisories) []string {
	var asked []string
	for _, m := range a.Matches {
		if m.Pending && !slices.Contains(asked, m.Dependency+"@"+m.Version) {
			asked = append(asked, m.Dependency+"@"+m.Version)
		}
	}
	return asked
}

// vexFile is the VEX, as an attachment.
type vexFile struct{ sbomFile }

func (f vexFile) VisitGetGraphVEXResponse(w http.ResponseWriter) error {
	return f.VisitGetGraphSBOMResponse(w)
}
