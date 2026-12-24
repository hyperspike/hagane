// Package graphsvc serves Hagane's code graph API from the graph database:
// it implements server.Graph over internal/codeboard/codegraph
// (docs/design/s5-graph.md, G4).
//
// The handlers have authorized the request before a call gets here. Each
// call then opens its graph transaction with that one repo in the caller's
// read grant, and nothing else, so the graph database's row-level security
// checks again what Hagane decided, and a query bug can't reach another
// repo's rows (§1.3).
package graphsvc

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/server"
)

// Service is a server.Graph over a graph database.
type Service struct {
	graph    *codegraph.Service
	findings *findings.Service
	git      server.Git
	// Analysis runs Codeboard's analysers on each build and stores their
	// findings (analyze.All: Go vet, the security rules, the source and
	// graph rules), as if the branch's writers uploaded them. It needs
	// findings.
	Analysis bool
	// changes caches merge commits' changes, for the planning file.
	changes changes
}

// New serves graph's reads, and its findings with fs (nil: none). Source
// is read from git at the commit each graph reflects (graph.Files is set
// to read it); without git, a graph has no source to show.
func New(graph *codegraph.Service, fs *findings.Service, git server.Git) *Service {
	s := &Service{graph: graph, findings: fs, git: git}
	if git != nil {
		graph.Files = s.readFile
	}
	return s
}

var _ server.Graph = (*Service)(nil)

// caller is r's reader with a grant to read r alone, and its org. A reader with no
// principal (an anonymous reader of a public repo) still needs one for the
// graph database's policies, which grant nothing without it: the repo's
// own id stands in, attributing nothing to anyone.
func caller(r server.GraphRepo) (access.Caller, uuid.UUID, error) {
	repo, err := uuid.Parse(r.ID)
	if err != nil {
		return access.Caller{}, uuid.Nil, fmt.Errorf("graph: repo id %q: %w", r.ID, err)
	}
	c := access.Caller{ID: repo, Kind: "anonymous", Grants: access.Grants{ReadRepos: []uuid.UUID{repo}}}
	// Reading a repo reads the settings its org applies to it, such as
	// which modules are the org's own.
	if org, err := uuid.Parse(r.OrgID); err == nil {
		c.Grants.ReadOrgs = []uuid.UUID{org}
	}
	// What of the planning file the caller reads (planning.md §6): its
	// issues with repo.issues.read, and of its projects those Hagane
	// says. The graph database hides the rest (codeboard 00069); this is
	// the only place a read's grants are made, so every read carries it.
	if r.Planning {
		c.Grants.PlanningRepos = []uuid.UUID{repo}
		for _, p := range r.Projects {
			if id, err := uuid.Parse(p); err == nil {
				c.Grants.ReadProjects = append(c.Grants.ReadProjects, id)
			}
		}
	}
	if r.Caller != "" {
		if c.ID, err = uuid.Parse(r.Caller); err != nil {
			return access.Caller{}, uuid.Nil, fmt.Errorf("graph: caller id %q: %w", r.Caller, err)
		}
		c.Kind = r.CallerKind
	}
	return c, repo, nil
}

// mapErr maps codegraph's errors onto server's. A graph the caller can't
// read is one with no graph, as an unreadable repo is not found.
func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, codegraph.ErrNoGraph):
		return server.ErrNoGraph
	case errors.As(err, new(*codegraph.DependencyNotFoundError)):
		return &server.GraphNotFound{Msg: err.Error()}
	case errors.Is(err, access.ErrNotFound):
		return server.ErrNoNode
	}
	if v := (*access.ValidationError)(nil); errors.As(err, &v) {
		return &server.GraphInvalid{Msg: v.Msg}
	}
	if a := (*codegraph.AmbiguousError)(nil); errors.As(err, &a) {
		return &server.GraphInvalid{Msg: a.Error()}
	}
	return err
}

// Report is the branch's graph report.
func (s *Service) Report(ctx context.Context, r server.GraphRepo, branch string, markdown bool) (api.GraphReport, error) {
	c, repo, err := caller(r)
	if err != nil {
		return api.GraphReport{}, err
	}
	g, rep, err := s.graph.GraphReport(ctx, c, codegraph.GraphRef{RepoID: repo, Ref: branch})
	if err != nil {
		return api.GraphReport{}, mapErr(err)
	}
	out := report(g, rep)
	// Findings are added per call, for their readers: the stored report
	// is every reader's, and uploads don't change it.
	fo, err := s.overview(ctx, r, g.Ref, rep)
	if err != nil {
		return api.GraphReport{}, err
	}
	if fo != nil {
		out.Findings = findingsOverview(fo)
	}
	if markdown {
		out.Markdown = rep.Markdown(g)
		if fo != nil {
			out.Markdown = fo.InsertMarkdown(out.Markdown)
		}
	}
	return out, nil
}

// Node is one node of the branch's graph with up to limit edges each way.
//
// dep, when set, names a dependency version's graph to read instead.
func (s *Service) Node(ctx context.Context, r server.GraphRepo, key string, p api.GetGraphNodeParams) (api.GraphNodeDetail, error) {
	branch, dep, limit := p.Ref, p.Dependency, p.Limit
	cr, err := read(r, branch, dep)
	if err != nil {
		return api.GraphNodeDetail{}, err
	}
	c, ref := cr.Caller, cr.ref
	// One more than asked says whether there are more, except at the
	// graph's own cap, where a full page is taken to mean there may be.
	ask := min(limit+1, codegraph.MaxLimit)
	g, d, err := s.graph.Node(ctx, c, ref, key, ask)
	if err != nil {
		return api.GraphNodeDetail{}, cr.mapErr(err)
	}
	if d.Node.Key != key {
		// A name resolved to a node: the API is keyed, and a key is
		// what the SPA links to.
		return api.GraphNodeDetail{}, cr.mapErr(server.ErrNoNode)
	}
	out := api.GraphNodeDetail{Ref: g.Ref, CommitId: g.HeadCommit, Node: node(d.Node), Hotspot: d.Hotspot,
		Neighbors: []api.GraphNeighbor{}}
	more := func(n int) bool { return n > limit || (ask == codegraph.MaxLimit && n >= ask) }
	out.MoreOutgoing, out.MoreIncoming = more(len(d.Out)), more(len(d.In))
	for _, n := range d.Out[:min(len(d.Out), limit)] {
		out.Neighbors = append(out.Neighbors, neighbor(n))
	}
	for _, n := range d.In[:min(len(d.In), limit)] {
		out.Neighbors = append(out.Neighbors, neighbor(n))
	}
	for _, u := range d.ExternalUses {
		e := api.GraphExternalUse{EdgeKind: u.Kind, Dependency: u.Dependency, Target: u.Target, Line: u.Line,
			Provenance: u.Provenance}
		if u.Resolved != nil {
			e.Resolved = node(*u.Resolved)
		}
		out.ExternalUses = append(out.ExternalUses, e)
	}
	if p.IncludeSource {
		ns := []api.GraphNode{out.Node}
		if out.SourceNote, err = s.inlineSource(ctx, r, cr, g, p.SourceChars, ns, true); err != nil {
			return api.GraphNodeDetail{}, err
		}
		out.Node = ns[0]
	}
	if dep == "" {
		w, err := s.within(ctx, r, g.Ref, d.Node)
		if err != nil {
			return api.GraphNodeDetail{}, err
		}
		if w != nil {
			out.Findings = *w
		}
	}
	if id := d.Node.Community; id != nil {
		_, cd, err := s.graph.Community(ctx, c, ref, id, "", 1)
		if err != nil && !errors.Is(err, access.ErrNotFound) {
			return api.GraphNodeDetail{}, cr.mapErr(err)
		}
		if err == nil {
			out.Community = community(cd.Community)
		}
	}
	return out, nil
}

// Impact is what a change does to the base branch's graph.
func (s *Service) Impact(ctx context.Context, r server.GraphRepo, in server.GraphImpactInput) (api.GraphImpact, error) {
	c, repo, err := caller(r)
	if err != nil {
		return api.GraphImpact{}, err
	}
	// Without a head graph, codegraph measures the change by its files.
	im, err := s.graph.Impact(ctx, c, codegraph.ImpactInput{RepoID: repo, Base: in.Base, Head: in.Head, Files: in.Files})
	if err != nil {
		return api.GraphImpact{}, mapErr(err)
	}
	return impact(im), nil
}
