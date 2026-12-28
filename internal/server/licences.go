package server

import (
	"bytes"
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/agenthide"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/licences"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/sbom"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Licence compliance (00348, docs/design/licence-compliance.md): the
// licences of a repo's dependencies, as the code graph read them for the
// SBOM, decided by the enterprise's and the org's licence policies, most
// restrictively. A branch's report, a pull request's changes, and a merge
// blocker where a ruleset's licence_compliance rule applies.

// ---- Policies ----

func policyLayerAPI(rules []byte, unlisted, unknown string, ignored []string, skipDev bool, row db.LicencePolicyRow) api.LicencePolicyLayer {
	out := api.LicencePolicyLayer{Rules: []api.LicencePolicyRule{}, Unlisted: api.LicenceAction(unlisted), Unknown: api.LicenceAction(unknown),
		Ignored: ignored, SkipDevelopment: skipDev, UpdatedAt: row.UpdatedAt, UpdatedBy: row.UpdatedByLogin}
	var rs []licences.Rule
	_ = json.Unmarshal(rules, &rs)
	for _, r := range rs {
		out.Rules = append(out.Rules, api.LicencePolicyRule{Licence: r.Licence, Action: api.LicenceAction(r.Action), Note: r.Note})
	}
	if out.Ignored == nil {
		out.Ignored = []string{}
	}
	return out
}

func layerOf(row db.LicencePolicyRow) api.LicencePolicyLayer {
	return policyLayerAPI(row.Rules, row.Unlisted, row.Unknown, row.Ignored, row.SkipDevelopment, row)
}

// licencePolicy is l's policy (an org's or the enterprise's) and, for an
// org, the enterprise's beside it.
func licencePolicy(ctx context.Context, l layer) (api.LicencePolicy, error) {
	rows, err := q(ctx).LicencePolicy(ctx, db.LicencePolicyParams{EnterpriseID: l.eid, OrgID: l.oid})
	if err != nil {
		return api.LicencePolicy{}, internalError(err)
	}
	var out api.LicencePolicy
	if len(rows) > 0 {
		out.Set, out.Policy = true, layerOf(rows[0])
	}
	if l.oid != nil {
		ent, err := q(ctx).LicencePolicy(ctx, db.LicencePolicyParams{EnterpriseID: l.eid})
		if err != nil {
			return api.LicencePolicy{}, internalError(err)
		}
		if len(ent) > 0 {
			out.Enterprise = layerOf(ent[0])
		}
	}
	return out, nil
}

// auditLayer is a policy as its audit record shows it.
func auditLayer(p api.LicencePolicy) any {
	if !p.Set {
		return nil
	}
	return map[string]any{"rules": p.Policy.Rules, "unlisted": p.Policy.Unlisted, "unknown": p.Policy.Unknown,
		"ignored": p.Policy.Ignored, "skip_development": p.Policy.SkipDevelopment}
}

func (s *Server) setLicencePolicy(ctx context.Context, l layer, b *api.SetLicencePolicy) (api.LicencePolicy, error) {
	in := licences.Layer{Unlisted: licences.Action(b.Unlisted), Unknown: licences.Action(b.Unknown), Ignored: b.Ignored,
		SkipDevelopment: b.SkipDevelopment}
	for _, r := range b.Rules {
		in.Rules = append(in.Rules, licences.Rule{Licence: r.Licence, Action: licences.Action(r.Action), Note: r.Note})
	}
	if f, msg := licences.Check(&in); f != "" {
		return api.LicencePolicy{}, invalid(f, msg)
	}
	if in.Rules == nil {
		in.Rules = []licences.Rule{}
	}
	ignored := slices.Compact(slices.Sorted(slices.Values(in.Ignored)))
	if ignored == nil {
		ignored = []string{}
	}
	rulesJSON, _ := json.Marshal(in.Rules)
	was, err := licencePolicy(ctx, l)
	if err != nil {
		return api.LicencePolicy{}, err
	}
	if l.oid != nil {
		err = q(ctx).SetLicencePolicy(ctx, db.SetLicencePolicyParams{EnterpriseID: l.eid, OrgID: l.oid, Rules: rulesJSON,
			Unlisted: string(in.Unlisted), Unknown: string(in.Unknown), Ignored: ignored, SkipDevelopment: in.SkipDevelopment, Now: s.now()})
	} else {
		err = q(ctx).SetEnterpriseLicencePolicy(ctx, db.SetEnterpriseLicencePolicyParams{EnterpriseID: l.eid, Rules: rulesJSON,
			Unlisted: string(in.Unlisted), Unknown: string(in.Unknown), Ignored: ignored, SkipDevelopment: in.SkipDevelopment, Now: s.now()})
	}
	if err != nil {
		return api.LicencePolicy{}, internalError(err)
	}
	out, err := licencePolicy(ctx, l)
	if err != nil {
		return api.LicencePolicy{}, err
	}
	st := stateFrom(ctx)
	st.resource = licenceResource(l)
	st.detail = map[string]any{"level": l.level, "policy": auditLayer(out), "was": auditLayer(was)}
	return out, nil
}

func licenceResource(l layer) string {
	if l.oid != nil {
		return "org:" + l.oid.String()
	}
	return "enterprise:" + l.eid.String()
}

func deleteLicencePolicy(ctx context.Context, l layer) error {
	was, err := licencePolicy(ctx, l)
	if err != nil {
		return err
	}
	n, err := q(ctx).DeleteLicencePolicy(ctx, db.DeleteLicencePolicyParams{EnterpriseID: l.eid, OrgID: l.oid})
	if err != nil {
		return internalError(err)
	}
	if n == 0 {
		return problem(http.StatusNotFound, "not_found", "There is no licence policy to remove.")
	}
	st := stateFrom(ctx)
	st.resource = licenceResource(l)
	st.detail = map[string]any{"level": l.level, "was": auditLayer(was)}
	return nil
}

func (s *Server) GetOrgLicencePolicy(ctx context.Context, req api.GetOrgLicencePolicyRequestObject) (api.GetOrgLicencePolicyResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := licencePolicy(ctx, l)
	if err != nil {
		return nil, err
	}
	return api.GetOrgLicencePolicy200JSONResponse(out), nil
}

func (s *Server) SetOrgLicencePolicy(ctx context.Context, req api.SetOrgLicencePolicyRequestObject) (api.SetOrgLicencePolicyResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.setLicencePolicy(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetOrgLicencePolicy200JSONResponse(out), nil
}

func (s *Server) DeleteOrgLicencePolicy(ctx context.Context, req api.DeleteOrgLicencePolicyRequestObject) (api.DeleteOrgLicencePolicyResponseObject, error) {
	l, err := orgLayer(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := deleteLicencePolicy(ctx, l); err != nil {
		return nil, err
	}
	return api.DeleteOrgLicencePolicy204Response{}, nil
}

func (s *Server) GetEnterpriseLicencePolicy(ctx context.Context, req api.GetEnterpriseLicencePolicyRequestObject) (api.GetEnterpriseLicencePolicyResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := licencePolicy(ctx, l)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseLicencePolicy200JSONResponse(out), nil
}

func (s *Server) SetEnterpriseLicencePolicy(ctx context.Context, req api.SetEnterpriseLicencePolicyRequestObject) (api.SetEnterpriseLicencePolicyResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.setLicencePolicy(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetEnterpriseLicencePolicy200JSONResponse(out), nil
}

func (s *Server) DeleteEnterpriseLicencePolicy(ctx context.Context, req api.DeleteEnterpriseLicencePolicyRequestObject) (api.DeleteEnterpriseLicencePolicyResponseObject, error) {
	l, err := enterpriseLayer(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	if err := deleteLicencePolicy(ctx, l); err != nil {
		return nil, err
	}
	return api.DeleteEnterpriseLicencePolicy204Response{}, nil
}

// repoLicencePolicy is the policies that apply to repo rid, prepared, and
// which they are.
func repoLicencePolicy(ctx context.Context, rid uuid.UUID) (licences.Policy, []api.LicencePolicyRef, error) {
	rows, err := q(ctx).RepoLicencePolicies(ctx, rid)
	if err != nil {
		return nil, nil, internalError(err)
	}
	var p licences.Policy
	refs := []api.LicencePolicyRef{}
	for _, r := range rows {
		l := licences.Layer{Level: r.Level, Name: r.LayerName, Unlisted: licences.Action(r.Unlisted), Unknown: licences.Action(r.Unknown),
			Ignored: r.Ignored, SkipDevelopment: r.SkipDevelopment}
		_ = json.Unmarshal(r.Rules, &l.Rules)
		p = append(p, l)
		refs = append(refs, api.LicencePolicyRef{Level: api.LicencePolicyRefLevel(r.Level), Name: r.LayerName})
	}
	return p.Prepare(), refs, nil
}

// ---- Deciding a branch's dependencies ----

// depName is a dependency's ecosystem:name.
func depName(d sbom.Dep) string { return d.Ecosystem + ":" + d.Name }

// viaChains are, for each dependency no manifest declares, the shortest
// chain of dependencies from one that a manifest declares to the one that
// brings it in, by key.
func viaChains(doc sbom.Doc) map[string][]string {
	byKey := map[string]sbom.Dep{}
	for _, d := range doc.Deps {
		byKey[d.Key] = d
	}
	next := map[string][]string{}
	for _, e := range doc.Edges {
		next[e.From] = append(next[e.From], e.To)
	}
	parent := map[string]string{}
	seen := map[string]bool{}
	var queue []string
	for _, d := range doc.Deps {
		if d.Direct {
			seen[d.Key] = true
			queue = append(queue, d.Key)
		}
	}
	slices.Sort(queue)
	for len(queue) > 0 {
		k := queue[0]
		queue = queue[1:]
		to := next[k]
		slices.Sort(to)
		for _, t := range to {
			if !seen[t] {
				seen[t], parent[t] = true, k
				queue = append(queue, t)
			}
		}
	}
	out := map[string][]string{}
	for k := range parent {
		var chain []string
		for p, ok := parent[k]; ok; p, ok = parent[p] {
			if d, found := byKey[p]; found {
				chain = append(chain, depName(d))
			} else {
				chain = append(chain, p)
			}
		}
		slices.Reverse(chain)
		out[k] = chain
	}
	return out
}

// decideDeps is each dependency version of doc decided by p.
func decideDeps(doc sbom.Doc, p licences.Policy) []api.LicenceDependency {
	via := viaChains(doc)
	out := []api.LicenceDependency{}
	for _, d := range doc.Deps {
		scope := sbom.Scope(&d)
		versions := d.Versions
		if len(versions) == 0 {
			versions = []string{""}
		}
		for _, v := range versions {
			lic := d.Licences[v]
			dec := p.Decide(licences.Dep{Key: depName(d), Licence: lic, Development: scope == "optional", Excluded: scope == "excluded"})
			row := api.LicenceDependency{Dependency: depName(d), Ecosystem: d.Ecosystem, Name: d.Name, Version: v, Licence: lic,
				Direct: d.Direct, Scope: api.LicenceDependencyScope(scope), Manifests: d.Manifests, Via: via[d.Key],
				Decision: decisionAPI(dec)}
			if row.Manifests == nil {
				row.Manifests = []string{}
			}
			if row.Via == nil {
				row.Via = []string{}
			}
			out = append(out, row)
		}
	}
	sortDecided(out, func(d api.LicenceDependency) api.LicenceDependency { return d })
	return out
}

func decisionAPI(d licences.Decision) api.LicenceDecision {
	return api.LicenceDecision{Action: api.LicenceAction(d.Action), By: api.LicenceDecisionBy(d.Kind), Level: api.LicenceDecisionLevel(d.Level),
		Rule: d.Rule, Note: d.Note, Reason: d.Reason()}
}

// sortDecided puts denied first, then those for review, then by name and
// version.
func sortDecided[T any](xs []T, dep func(T) api.LicenceDependency) {
	slices.SortStableFunc(xs, func(a, b T) int {
		x, y := dep(a), dep(b)
		return cmp.Or(licences.Action(y.Decision.Action).Rank()-licences.Action(x.Decision.Action).Rank(),
			strings.Compare(x.Dependency, y.Dependency), strings.Compare(x.Version, y.Version))
	})
}

// licenceReport is a branch's report.
func licenceReport(doc sbom.Doc, p licences.Policy, refs []api.LicencePolicyRef) api.LicenceReport {
	out := api.LicenceReport{Ref: doc.Ref, CommitId: doc.Commit, BuiltAt: doc.Created, Policies: refs, Licences: []api.LicenceCount{}}
	out.Dependencies = decideDeps(doc, p)
	counts := map[string]*api.LicenceCount{}
	for _, d := range out.Dependencies {
		out.Summary.Dependencies++
		switch d.Decision.Action {
		case api.LicenceDeny:
			out.Summary.Denied++
		case api.LicenceReview:
			out.Summary.Review++
		default:
			out.Summary.Allowed++
		}
		if d.Licence == "" {
			out.Summary.Unknown++
		}
		c := counts[d.Licence]
		if c == nil {
			c = &api.LicenceCount{Licence: d.Licence, Action: api.LicenceAllow}
			counts[d.Licence] = c
		}
		c.Dependencies++
		if licences.Action(d.Decision.Action).Rank() > licences.Action(c.Action).Rank() {
			c.Action = d.Decision.Action
		}
	}
	for _, c := range counts {
		out.Licences = append(out.Licences, *c)
	}
	slices.SortFunc(out.Licences, func(a, b api.LicenceCount) int {
		return cmp.Or(b.Dependencies-a.Dependencies, strings.Compare(a.Licence, b.Licence))
	})
	return out
}

func (s *Server) branchLicences(ctx context.Context, repo GraphRepo, rid uuid.UUID, ref string) (api.LicenceReport, error) {
	doc, err := s.graph.SBOM(ctx, repo, ref)
	if err != nil {
		return api.LicenceReport{}, err
	}
	hid, err := s.hiddenFor(ctx, rid.String())
	if err != nil {
		return api.LicenceReport{}, err
	}
	hideSBOM(hid, &doc)
	p, refs, err := repoLicencePolicy(ctx, rid)
	if err != nil {
		return api.LicenceReport{}, err
	}
	return licenceReport(doc, p, refs), nil
}

// GetGraphLicences is the getGraphLicences operation.
func (s *Server) GetGraphLicences(ctx context.Context, req api.GetGraphLicencesRequestObject) (api.GetGraphLicencesResponseObject, error) {
	p, r := req.Params, s.repoFrom(ctx)
	body, etag, same, err := graphRead(s, ctx, &p.Ref, "graph-licences", p.IfNoneMatch, func(repo GraphRepo) (api.LicenceReport, error) {
		return s.branchLicences(ctx, repo, uuid.MustParse(r.ID), p.Ref)
	})
	if err != nil || same {
		return api.GetGraphLicences304Response{Headers: api.NotModifiedResponseResponseHeaders{ETag: etag}}, err
	}
	return api.GetGraphLicences200JSONResponse{Body: body, Headers: api.GetGraphLicences200ResponseHeaders{ETag: etag, CacheControl: cacheRevalidate}}, nil
}

// csvCell keeps a spreadsheet from reading a cell as a formula.
func csvCell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

// licenceCSV is the report's dependencies as CSV.
func licenceCSV(rep api.LicenceReport) ([]byte, error) {
	var b bytes.Buffer
	w := csv.NewWriter(&b)
	_ = w.Write([]string{"ecosystem", "name", "version", "licence", "action", "decided_by", "level", "rule", "reason", "direct",
		"scope", "manifests", "via"})
	for _, d := range rep.Dependencies {
		row := []string{d.Ecosystem, d.Name, d.Version, d.Licence, string(d.Decision.Action), string(d.Decision.By),
			string(d.Decision.Level), d.Decision.Rule, d.Decision.Reason, fmt.Sprint(d.Direct), string(d.Scope),
			strings.Join(d.Manifests, " "), strings.Join(d.Via, " ")}
		for i := range row {
			row[i] = csvCell(row[i])
		}
		_ = w.Write(row)
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

// ExportGraphLicences is the exportGraphLicences operation.
func (s *Server) ExportGraphLicences(ctx context.Context, req api.ExportGraphLicencesRequestObject) (api.ExportGraphLicencesResponseObject, error) {
	p, r := req.Params, s.repoFrom(ctx)
	format := p.Format
	if format == "" {
		format = api.ExportGraphLicencesParamsFormatCsv
	}
	if !format.Valid() {
		return nil, invalid("format", "csv or json")
	}
	var commit string
	body, _, _, err := graphRead(s, ctx, &p.Ref, "graph-licences-"+string(format), "", func(repo GraphRepo) ([]byte, error) {
		rep, err := s.branchLicences(ctx, repo, uuid.MustParse(r.ID), p.Ref)
		if err != nil {
			return nil, err
		}
		commit = rep.CommitId
		if format == api.ExportGraphLicencesParamsFormatJson {
			return json.MarshalIndent(rep, "", "  ")
		}
		return licenceCSV(rep)
	})
	if err != nil {
		return nil, err
	}
	ctype, ext := "text/csv; charset=utf-8", ".csv"
	if format == api.ExportGraphLicencesParamsFormatJson {
		ctype, ext = "application/json", ".json"
	}
	short := commit
	if len(short) > 12 {
		short = short[:12]
	}
	return licenceFile{body: body, ctype: ctype, name: r.Name + "-" + short + "-licences" + ext}, nil
}

// licenceFile is the export, as an attachment.
type licenceFile struct {
	body        []byte
	ctype, name string
}

func (f licenceFile) VisitExportGraphLicencesResponse(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", f.ctype)
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.name}))
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(f.body)
	return err
}

// ---- Pull requests ----

// licenceTarget is what a pull request's licence changes are read from.
type licenceTarget struct {
	sets             []rules.Ruleset
	repo             rules.Repo
	baseRef, headRef string
	headSha          string
	headRepo         *uuid.UUID // a fork's, for a cross-repo pull request
	crossRepo        bool
	// hid, for an agent's read, leaves out the dependencies only files
	// hidden from it declare (hideSBOM); merge blockers read without it.
	hid *agenthide.Matcher
}

func isNoGraph(err error) bool {
	ng := (*NoGraphError)(nil)
	return errors.Is(err, ErrNoGraph) || errors.As(err, &ng)
}

// pullLicences are the licence changes a pull request brings in: the
// dependency versions its head's graph has and its base's doesn't, where
// the dependency is new or its licence differs.
func (s *Server) pullLicences(ctx context.Context, sc scope, t licenceTarget) (out api.PullLicences, err error) {
	out = api.PullLicences{State: api.PullLicencesNoGraph, BaseRef: t.baseRef, HeadSha: t.headSha, Rulesets: []string{},
		Changes: []api.LicenceChange{}}
	lrules := rules.LicenceRules(t.sets, t.repo, fullRef(t.baseRef))
	for _, r := range lrules {
		if !slices.Contains(out.Rulesets, r.Ruleset) {
			out.Rulesets = append(out.Rulesets, r.Ruleset)
		}
	}
	pol, refs, err := repoLicencePolicy(ctx, sc.rid)
	if err != nil {
		return out, err
	}
	out.Policies = refs
	denied := -1 // every dependency's, when an agent's answer leaves some out
	defer func() {
		// Nothing can be denied without a policy, so then nothing waits.
		pending := out.State != api.PullLicencesChecked && len(pol) > 0
		d := max(out.Summary.Denied, denied)
		for _, r := range lrules {
			out.Blocking = out.Blocking || (!r.Evaluate && !r.Bypassed && (pending || d > 0))
		}
	}()
	if s.graph == nil {
		return out, nil
	}
	base, err := s.graph.SBOM(ctx, graphRepo(ctx, sc.repo), t.baseRef)
	switch {
	case isNoGraph(err):
		return out, nil
	case err != nil:
		return out, err
	}
	out.BaseCommitId = base.Commit
	headRepo := sc.repo
	if t.crossRepo {
		if t.headRepo == nil {
			return out, nil
		}
		row, err := q(ctx).GetRepo(ctx, *t.headRepo)
		if store.NotFound(err) {
			return out, nil
		}
		if err != nil {
			return out, internalError(err)
		}
		headRepo = fromGetRepo(row)
	}
	head, err := s.graph.SBOM(ctx, graphRepo(ctx, headRepo), t.headRef)
	if err != nil && !isNoGraph(err) {
		return out, err
	}
	built := err == nil
	if built {
		out.HeadCommitId = head.Commit
	}
	if !built || head.Commit != t.headSha {
		out.State = api.PullLicencesStale
		if !built {
			out.State = api.PullLicencesNoGraph
		}
		// A build still to come.
		builds, err := s.store.Queries().GraphBuildsOf(ctx, db.GraphBuildsOfParams{RepoID: uuid.MustParse(headRepo.ID), Now: s.now()})
		if err != nil {
			return out, internalError(err)
		}
		for _, b := range builds {
			if b.Branch != t.headRef {
				continue
			}
			if b.State == "failed" {
				out.State, out.BuildError = api.PullLicencesFailed, b.LastError
			} else {
				out.State = api.PullLicencesBuilding
			}
		}
		return out, nil
	}
	out.State = api.PullLicencesChecked
	if t.hid != nil {
		for _, c := range licenceChanges(decideDeps(base, pol), decideDeps(head, pol)) {
			if c.Dependency.Decision.Action == api.LicenceDeny {
				denied = max(denied, 0) + 1
			}
		}
		hideSBOM(t.hid, &base)
		hideSBOM(t.hid, &head)
	}
	out.Changes = licenceChanges(decideDeps(base, pol), decideDeps(head, pol))
	for _, c := range out.Changes {
		if c.Change == api.LicenceAdded {
			out.Summary.Added++
		} else {
			out.Summary.Changed++
		}
		switch c.Dependency.Decision.Action {
		case api.LicenceDeny:
			out.Summary.Denied++
		case api.LicenceReview:
			out.Summary.Review++
		}
	}
	return out, nil
}

// licenceChanges are head's dependency versions that base lacks, where the
// dependency is new or the version's licence isn't one of base's versions'.
func licenceChanges(base, head []api.LicenceDependency) []api.LicenceChange {
	type had struct {
		versions map[string]bool
		licences []string
	}
	was := map[string]*had{}
	for _, d := range base {
		h := was[d.Dependency]
		if h == nil {
			h = &had{versions: map[string]bool{}}
			was[d.Dependency] = h
		}
		h.versions[d.Version] = true
		if !slices.Contains(h.licences, d.Licence) {
			h.licences = append(h.licences, d.Licence)
		}
	}
	out := []api.LicenceChange{}
	for _, d := range head {
		h := was[d.Dependency]
		switch {
		case h == nil:
			out = append(out, api.LicenceChange{Change: api.LicenceAdded, Dependency: d, PreviousLicences: []string{}})
		case h.versions[d.Version] || sameLicence(h.licences, d.Licence):
		default:
			prev := slices.Clone(h.licences)
			slices.Sort(prev)
			out = append(out, api.LicenceChange{Change: api.LicenceChanged, Dependency: d, PreviousLicences: prev})
		}
	}
	sortDecided(out, func(c api.LicenceChange) api.LicenceDependency { return c.Dependency })
	return out
}

// sameLicence says lic is one of ls, as expressions (whatever the order).
func sameLicence(ls []string, lic string) bool {
	key := func(s string) string {
		if n, err := licences.Parse(s); err == nil {
			return n.Key()
		}
		return s
	}
	k := key(lic)
	for _, l := range ls {
		if key(l) == k {
			return true
		}
	}
	return false
}

// pullLicenceTarget is a pull request's target, from its rows.
func (s *Server) pullLicenceTarget(ctx context.Context, sc scope, i db.Issue, p db.Pull, sets []rules.Ruleset) licenceTarget {
	t := licenceTarget{sets: sets, repo: rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}, baseRef: p.BaseRef,
		headRef: p.HeadRef, headSha: p.HeadSha, headRepo: p.HeadRepoID, crossRepo: p.CrossRepo}
	if i.State == "open" && p.MergedAt == nil {
		if head, _, err := s.tips(ctx, sc, i, p); err == nil && head != "" {
			t.headSha = head
		}
	}
	return t
}

// GetPullLicences is the getPullLicences operation.
func (s *Server) GetPullLicences(ctx context.Context, req api.GetPullLicencesRequestObject) (api.GetPullLicencesResponseObject, error) {
	sc := s.issueScope(ctx)
	if !sc.has("repo.pulls.read") {
		return nil, noPull(req.Number)
	}
	i, p, err := s.getPull(ctx, sc, req.Number)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).RepoRulesets(ctx, sc.rid)
	if err != nil {
		return nil, internalError(err)
	}
	t := s.pullLicenceTarget(ctx, sc, i, p, repoRulesets(rows))
	if t.hid, err = s.hiddenFor(ctx, sc.repo.ID); err != nil {
		return nil, err
	}
	out, err := s.pullLicences(ctx, sc, t)
	if err != nil {
		return nil, err
	}
	return api.GetPullLicences200JSONResponse(out), nil
}

// licenceBlockers are the licence_compliance rules' blockers of a pull
// request at head.
func (s *Server) licenceBlockers(ctx context.Context, sc scope, p db.Pull, head string, sets []rules.Ruleset, lrules []rules.LicenceRule) ([]api.MergeBlocker, error) {
	t := licenceTarget{sets: sets, repo: rules.Repo{Name: sc.repo.Name, DefaultBranch: sc.repo.DefaultBranch}, baseRef: p.BaseRef,
		headRef: p.HeadRef, headSha: head, headRepo: p.HeadRepoID, crossRepo: p.CrossRepo}
	pl, err := s.pullLicences(ctx, sc, t)
	if err != nil {
		return nil, err
	}
	var msg string
	switch {
	case len(pl.Policies) == 0:
		return nil, nil
	case pl.State != api.PullLicencesChecked:
		why := map[api.PullLicencesState]string{
			api.PullLicencesNoGraph:  "a branch has no code graph",
			api.PullLicencesBuilding: "the head's code graph is being built",
			api.PullLicencesStale:    "the head's code graph isn't of its head commit yet",
			api.PullLicencesFailed:   "building the head's code graph failed",
		}[pl.State]
		msg = "Dependency licences aren't checked yet: " + why + "."
	case pl.Summary.Denied > 0:
		var names []string
		for _, c := range pl.Changes {
			if c.Dependency.Decision.Action != api.LicenceDeny {
				continue
			}
			lic := c.Dependency.Licence
			if lic == "" {
				lic = "licence not known"
			}
			names = append(names, fmt.Sprintf("%s@%s (%s)", c.Dependency.Dependency, c.Dependency.Version, lic))
		}
		if len(names) > 5 {
			names = append(names[:5], fmt.Sprintf("and %d more", len(names)-5))
		}
		msg = "The licence policy denies " + strings.Join(names, "; ") + "."
	default:
		return nil, nil
	}
	var out []api.MergeBlocker
	for _, r := range lrules {
		out = append(out, api.MergeBlocker{Kind: api.BlockerLicences, Message: msg, Ruleset: r.Ruleset, RulesetId: uuid.MustParse(r.RulesetID),
			Evaluate: r.Evaluate, Bypassed: r.Bypassed})
	}
	return out, nil
}
