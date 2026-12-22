package rpc

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"go.opentelemetry.io/otel/codes"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
)

// maxCheckProblems bounds the problems a check lists.
const maxCheckProblems = 200

// checkOptions are what blocks.
type checkOptions struct {
	minLevel      string
	categories    map[string]bool
	hotspotsBlock bool
}

// Check lists the problems a branch adds against its base: the CI ratchet.
func (g *graphService) Check(ctx context.Context, req *codeboardv1.CheckRequest) (*codeboardv1.CheckResponse, error) {
	ctx, span := telemetry.Tracer.Start(ctx, "graph.check")
	defer span.End()
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	opts, err := checkOptionsOf(req)
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err.Error())
	}
	if strings.TrimSpace(req.GetHead()) == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, "head is required")
	}
	d, err := g.graphs.Diff(ctx, p, req.GetScope(), req.GetRepo(), req.GetBase(), req.GetHead(), 1)
	if err != nil {
		var ve *memory.ValidationError
		switch {
		case errors.As(err, &ve):
			return nil, connect.NewError(connect.CodeInvalidArgument, ve.Msg)
		case errors.Is(err, memory.ErrNotFound):
			return nil, connect.NewError(connect.CodeNotFound, "graph not found or not visible to you")
		case errors.Is(err, memory.ErrForbidden):
			return nil, connect.NewError(connect.CodePermissionDenied, "reading the graph needs reader on the scope")
		}
		span.SetStatus(codes.Error, "check failed")
		g.logger.Error("graph check", "err", err)
		return nil, connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
	}
	var fd *findings.Diff
	if g.findings != nil {
		ref := codegraph.GraphRef{Scope: req.GetScope()}
		if fd, err = g.findings.BranchesAll(ctx, p, findings.BranchOf(ref, d.Base), findings.BranchOf(ref, d.Head)); err != nil {
			g.logger.Error("graph check findings", "err", err)
			return nil, connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
		}
	}
	problems, notes := checkProblems(d, fd, opts)
	res := &codeboardv1.CheckResponse{Passed: true, ProblemsTotal: int32(len(problems)), Notes: notes,
		BaseRef: d.Base.Ref, BaseCommit: d.Base.HeadCommit, HeadRef: d.Head.Ref, HeadCommit: d.Head.HeadCommit}
	for _, pr := range problems {
		if pr.Blocking {
			res.Passed = false
		}
	}
	res.Problems = problems[:min(len(problems), maxCheckProblems)]
	return res, nil
}

func checkOptionsOf(req *codeboardv1.CheckRequest) (checkOptions, error) {
	o := checkOptions{minLevel: strings.TrimSpace(req.GetMinLevel()), categories: map[string]bool{}, hotspotsBlock: req.GetHotspotsBlock()}
	switch o.minLevel {
	case "":
		o.minLevel = findings.LevelWarn
	case findings.LevelError, findings.LevelWarn, findings.LevelNote:
	default:
		return o, errors.New("min_level must be error, warning or note")
	}
	cats := req.GetCategories()
	if len(cats) == 0 {
		cats = []string{findings.Security, findings.Correctness}
	}
	for _, c := range cats {
		switch c = strings.TrimSpace(c); c {
		case findings.Security, findings.Correctness, findings.Style:
			o.categories[c] = true
		default:
			return o, fmt.Errorf("category %q must be security, correctness or style", c)
		}
	}
	return o, nil
}

func levelRank(l string) int {
	switch l {
	case findings.LevelError:
		return 0
	case findings.LevelWarn:
		return 1
	}
	return 2
}

// checkProblems turns a diff into problems, blocking first, and notes on
// what was not compared.
func checkProblems(d codegraph.GraphDiff, fd *findings.Diff, o checkOptions) ([]*codeboardv1.CheckProblem, []string) {
	var out []*codeboardv1.CheckProblem
	var notes []string
	if d.Warning != "" {
		notes = append(notes, d.Warning)
	}
	if d.Rules != nil {
		for _, v := range d.Rules.Introduced {
			pr := &codeboardv1.CheckProblem{Kind: "rule", Key: v.Key, Title: fmt.Sprintf("breaks %s (.codeboard/rules:%d)", v.Rule, v.Line),
				Blocking: true}
			var hops []string
			for i, h := range v.Path {
				if i == 0 {
					pr.Path, pr.Line = h.File, int32(h.Line)
				}
				hop := h.From + " -> " + h.To
				if h.File != "" {
					hop += fmt.Sprintf(" (%s:%d)", h.File, h.Line)
				}
				hops = append(hops, hop)
			}
			pr.Detail = strings.Join(append(slices.DeleteFunc([]string{v.Reason, v.Why}, func(s string) bool { return s == "" }), hops...), "; ")
			out = append(out, pr)
		}
	}
	if fd == nil {
		notes = append(notes, "findings were not compared: neither branch has uploads, or reading them needs writer on the scope")
	} else {
		for _, f := range fd.Introduced {
			out = append(out, &codeboardv1.CheckProblem{Kind: "finding", Key: f.Key, Title: fmt.Sprintf("%s %s %s (%s)", f.Severity, f.Tool, f.RuleID, f.Category),
				Path: f.Path, Line: int32(f.StartLine), Detail: f.Message,
				Blocking: o.categories[f.Category] && levelRank(f.Severity) <= levelRank(o.minLevel)})
		}
		for _, n := range fd.NotCompared {
			notes = append(notes, fmt.Sprintf("findings of %s were not compared: %s", n.Tool, n.Reason))
		}
		if fd.Incomplete {
			notes = append(notes, "a branch has more findings than a check reads; some new ones may be missing")
		}
	}
	if h := d.Hotspots; h != nil {
		for _, kind := range []struct {
			list []codegraph.HotspotChange
			what string
		}{{h.New, "new hotspot"}, {h.Worse, "hotspot made more complex"}} {
			for _, c := range kind.list {
				out = append(out, &codeboardv1.CheckProblem{Kind: "hotspot", Key: c.Key, Title: fmt.Sprintf("%s: %s", kind.what, c.Key),
					Path: c.File, Line: int32(c.StartLine),
					Detail:   fmt.Sprintf("complexity %d (was %d), file changed in %d recent commits", c.Complexity, c.Before, c.Commits),
					Blocking: o.hotspotsBlock})
			}
		}
		if h.NewTotal+h.WorseTotal > len(h.New)+len(h.Worse) {
			notes = append(notes, fmt.Sprintf("%d new and %d worse hotspots; the riskiest %d are listed", h.NewTotal, h.WorseTotal, len(h.New)+len(h.Worse)))
		}
	}
	slices.SortStableFunc(out, func(a, b *codeboardv1.CheckProblem) int {
		switch {
		case a.Blocking == b.Blocking:
			return 0
		case a.Blocking:
			return -1
		}
		return 1
	})
	return out, notes
}
