package graphsvc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/codeboard/access"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/server"
)

// Findings (server.GraphFindings). The graph database's findings policies
// read and write by the repo's write grant: the API has checked
// repo.findings.read or repo.findings.write, which only the repo's writers
// hold, so the caller here is granted write on that repo alone.

// writer is r's caller with write on r, which reads it too.
func writer(r server.GraphRepo) (access.Caller, uuid.UUID, error) {
	c, repo, err := caller(r)
	if err != nil {
		return c, repo, err
	}
	c.Grants.WriteRepos = []uuid.UUID{repo}
	return c, repo, nil
}

// findingsErr is mapErr for findings, whose ErrForbidden can't happen past
// the API's own check but would mean the grant was missing.
func findingsErr(err error) error {
	if errors.Is(err, access.ErrForbidden) {
		return errors.New("graph: findings refused the caller's write grant")
	}
	return mapErr(err)
}

// Findings lists a branch's findings.
func (s *Service) Findings(ctx context.Context, r server.GraphRepo, p api.ListGraphFindingsParams) (api.GraphFindingList, error) {
	if s.findings == nil {
		return api.GraphFindingList{}, server.ErrNoGraph
	}
	c, repo, err := writer(r)
	if err != nil {
		return api.GraphFindingList{}, err
	}
	in := findings.ListInput{RepoID: repo, Ref: p.Ref, Path: p.Path, Node: p.Node, Rule: p.Rule, Tool: p.Tool,
		Severity: string(p.Severity), Category: string(p.Category), IncludeSuppressed: p.IncludeSuppressed, Limit: p.Limit}
	if p.Baseline != "" {
		in.Baseline = &p.Baseline
	}
	l, err := s.findings.List(ctx, c, in)
	if errors.Is(err, codegraph.ErrNoGraph) && in.Baseline != nil {
		return api.GraphFindingList{}, s.missing(ctx, r, p.Ref, p.Baseline)
	}
	if err != nil {
		return api.GraphFindingList{}, findingsErr(err)
	}
	out := api.GraphFindingList{Ref: l.Graph.Ref, CommitId: l.Graph.HeadCommit, Findings: make([]api.GraphFinding, 0, len(l.Findings)),
		Counts: make([]api.GraphFindingCount, 0, len(l.Counts)), New: l.New,
		NotCompared: make([]struct {
			Reason string `json:"reason"`
			Tool   string `json:"tool"`
		}, 0, len(l.NotCompared))}
	if l.Baseline != nil {
		out.BaselineRef = l.Baseline.Ref
	}
	for _, f := range l.Findings {
		out.Findings = append(out.Findings, finding(f))
	}
	for _, n := range l.Counts {
		out.Counts = append(out.Counts, api.GraphFindingCount{Tool: n.Tool, RuleId: n.RuleID, Category: n.Category, N: n.N})
	}
	for _, n := range l.NotCompared {
		out.NotCompared = append(out.NotCompared, struct {
			Reason string `json:"reason"`
			Tool   string `json:"tool"`
		}{Reason: n.Reason, Tool: n.Tool})
	}
	return out, nil
}

// UploadFindings stores a SARIF upload.
func (s *Service) UploadFindings(ctx context.Context, r server.GraphRepo, in api.GraphFindingsUpload) (api.GraphFindingsUploadResult, error) {
	if s.findings == nil {
		return api.GraphFindingsUploadResult{}, server.ErrNoGraph
	}
	c, repo, err := writer(r)
	if err != nil {
		return api.GraphFindingsUploadResult{}, err
	}
	raw, err := json.Marshal(in.Sarif)
	if err != nil {
		return api.GraphFindingsUploadResult{}, err
	}
	root := in.Root
	if root == "" {
		root = "/"
	}
	runs, err := findings.ParseSARIF(bytes.NewReader(raw), root)
	if err != nil {
		return api.GraphFindingsUploadResult{}, &server.GraphInvalid{Msg: "sarif: " + err.Error()}
	}
	res, err := s.findings.Upload(ctx, c, findings.UploadInput{RepoID: repo, Ref: in.Ref, Commit: in.CommitId, Runs: runs})
	if err != nil {
		return api.GraphFindingsUploadResult{}, findingsErr(err)
	}
	out := api.GraphFindingsUploadResult{Ref: res.Graph.Ref, CommitId: res.Graph.HeadCommit, Tools: make([]api.GraphFindingsToolResult, 0, len(res.Tools))}
	for _, t := range res.Tools {
		out.Tools = append(out.Tools, api.GraphFindingsToolResult{Tool: t.Tool, Stored: t.Stored, Suppressed: t.Suppressed,
			Replaced: t.Replaced, Skipped: t.Skipped, Introduced: t.Introduced, Fixed: t.Fixed, Baseline: t.Baseline,
			StyleSkipped: t.StyleSkipped})
	}
	return out, nil
}

func finding(f findings.Stored) api.GraphFinding {
	return api.GraphFinding{Key: f.Key, Tool: f.Tool, ToolVersion: f.ToolVersion, RuleId: f.RuleID,
		Severity: api.GraphFindingSeverity(f.Severity), Category: api.GraphFindingCategory(f.Category), Path: f.Path,
		StartLine: f.StartLine, EndLine: f.EndLine, Node: f.Node, Message: f.Message, Suppressed: f.Suppressed,
		FoundCommit: f.FoundCommit, FirstSeenCommit: f.FirstSeenCommit, InBaseline: f.InBaseline}
}

// Findings in the node and report reads, as Codeboard's graph_node and
// graph_report showed them to writers: only for a caller the API found
// holding repo.findings.read (GraphRepo.Findings), and never in a
// dependency's graph.

// within is the findings inside n, or nil.
func (s *Service) within(ctx context.Context, r server.GraphRepo, ref string, n codegraph.NodeView) (*api.GraphFindingsWithin, error) {
	if s.findings == nil || !r.Findings {
		return nil, nil
	}
	var span findings.Span
	switch {
	case n.File == "":
		return nil, nil
	case n.Kind == "file":
		span = findings.Span{Path: n.File}
	case n.StartLine > 0 && n.EndLine >= n.StartLine:
		span = findings.Span{Path: n.File, Start: n.StartLine, End: n.EndLine}
	default:
		return nil, nil
	}
	c, repo, err := writer(r)
	if err != nil {
		return nil, err
	}
	w, err := s.findings.Within(ctx, c, findings.Branch{RepoID: repo, Ref: ref}, nil, []findings.Span{span})
	if err != nil || w == nil || w.Total == 0 {
		return nil, findingsErr(err)
	}
	out := &api.GraphFindingsWithin{Total: w.Total, Findings: make([]api.GraphFinding, 0, len(w.Findings))}
	for _, f := range w.Findings {
		out.Findings = append(out.Findings, finding(f))
	}
	return out, nil
}

// overview is the branch's findings in brief, or nil.
func (s *Service) overview(ctx context.Context, r server.GraphRepo, ref string, rep codegraph.Report) (*findings.Overview, error) {
	if s.findings == nil || !r.Findings {
		return nil, nil
	}
	c, repo, err := writer(r)
	if err != nil {
		return nil, err
	}
	hot := make([]string, 0, len(rep.Hotspots))
	for _, h := range rep.Hotspots {
		hot = append(hot, h.Key)
	}
	o, err := s.findings.Overview(ctx, c, findings.Branch{RepoID: repo, Ref: ref}, hot)
	if err != nil || o == nil || o.Total == 0 {
		return nil, findingsErr(err)
	}
	return o, nil
}

func findingsOverview(o *findings.Overview) api.GraphFindingsOverview {
	out := api.GraphFindingsOverview{Total: o.Total, BySeverity: o.BySeverity, ByCategory: o.ByCategory,
		Rules: make([]api.GraphFindingCount, 0, len(o.Rules)), Nodes: nodeCounts(o.Nodes), InHotspots: nodeCounts(o.InHotspots)}
	for _, n := range o.Rules {
		out.Rules = append(out.Rules, api.GraphFindingCount{Tool: n.Tool, RuleId: n.RuleID, Category: n.Category, N: n.N})
	}
	if len(o.InHotspots) == 0 {
		out.InHotspots = nil
	}
	return out
}

func nodeCounts(ns []findings.NodeCount) []api.GraphFindingNodeCount {
	out := make([]api.GraphFindingNodeCount, 0, len(ns))
	for _, n := range ns {
		out = append(out, api.GraphFindingNodeCount{Node: n.Node, N: n.N, Security: n.Security})
	}
	return out
}
