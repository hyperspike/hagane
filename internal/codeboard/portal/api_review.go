package portal

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/secrets"
	"github.com/hyperspike/hagane/internal/codeboard/sourcepolicy"
)

// Review actions. Each runs the same service call the server-rendered form
// did, as a browser review (memory.AuthPortal: a session plus the CSRF
// header, checked by apiAuth), and answers with what happened and where to
// go next. A repeated submit lands on the same result.

var outcomeMessages = map[apigen.ActionResultOutcome]string{
	apigen.ActionResultOutcomeApproved:          "Approved. This exact revision is now trusted.",
	apigen.ActionResultOutcomeRejected:          "Rejected. The memory stays visible as unapproved knowledge until it is archived.",
	apigen.ActionResultOutcomeArchived:          "Archived. It no longer appears in default views.",
	apigen.ActionResultOutcomeSuperseded:        "Superseded. The replacement enters the review queue.",
	apigen.ActionResultOutcomePromoted:          "Promoted to the parent scope. The original is superseded and the parent memory is approved.",
	apigen.ActionResultOutcomeRequested:         "Promotion requested. Reviewers of the parent scope will see this exact snapshot in their queue.",
	apigen.ActionResultOutcomeAccepted:          "Accepted. The memory now lives in this scope and is inherited by everything below.",
	apigen.ActionResultOutcomePromotionRejected: "Promotion request rejected. It has no effect.",
	apigen.ActionResultOutcomeCancelled:         "Promotion request cancelled.",
	apigen.ActionResultOutcomeImportSuperseded:  "Superseded, as its decision record says. The replacement is the memory imported from the newer record.",
	apigen.ActionResultOutcomeOverride:          "Override proposed as a new revision. It takes effect only after a maintainer approves that exact revision; until then both memories are shown.",
}

const (
	warnConsent       = "Approved, but the promotion was not requested: you must tick the consent box to share the snapshot with the parent scope's reviewers."
	warnPromoteFailed = "Approved, but the promotion could not be completed (the memory or your authority changed). Try Promote again from this page."
)

func result(o apigen.ActionResultOutcome, memoryID uuid.UUID) apigen.ActionResult {
	return apigen.ActionResult{Outcome: o, Message: outcomeMessages[o], MemoryId: memoryID}
}

func promotionResult(o apigen.ActionResultOutcome, requestID uuid.UUID) apigen.ActionResult {
	return apigen.ActionResult{Outcome: o, Message: outcomeMessages[o], PromotionId: requestID}
}

func (s *apiServer) ApproveMemory(ctx context.Context, rq apigen.ApproveMemoryRequestObject) (apigen.ApproveMemoryResponseObject, error) {
	pr, id, b := principal(ctx), rq.Id, rq.Body
	in := memory.ReviewInput{ID: id, Revision: b.Revision, ExpectedStateVersion: b.StateVersion, Note: strings.TrimSpace(b.Note)}
	if _, err := s.p.o.Memory.Approve(ctx, pr, in); err != nil {
		if errors.Is(err, memory.ErrNotActive) {
			if res, done := s.alreadyPromoted(ctx, pr, id); done {
				return apigen.ApproveMemory200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(res)}, nil
			}
		}
		// A double submit carries the state version from before the first
		// click. If that revision is now approved, the intent is met.
		var c *memory.ConflictError
		if !errors.As(err, &c) || !s.alreadyDecided(ctx, pr, id, in.Revision, "approved") {
			return nil, err
		}
	}
	res := result(apigen.ActionResultOutcomeApproved, id)
	if b.Promote {
		// Promotion needs its own explicit consent.
		if !b.Consent {
			res.Warning = warnConsent
		} else {
			res = s.doPromote(ctx, pr, memory.PromotionInput{ID: id, Revision: in.Revision, Rationale: strings.TrimSpace(b.PromoteRationale)}, true)
		}
	}
	return apigen.ApproveMemory200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(res)}, nil
}

// alreadyDecided reports whether the memory's current revision is the one
// the request named and already carries the wanted review decision.
func (s *apiServer) alreadyDecided(ctx context.Context, pr memory.Principal, id uuid.UUID, revision int, decision string) bool {
	m, err := s.p.o.Memory.Get(ctx, pr, id, "")
	return err == nil && m.Revision == revision && m.Review != nil && m.Review.Decision == decision &&
		(decision != "approved" || m.Trust == memory.TrustApproved)
}

func (s *apiServer) RejectMemory(ctx context.Context, rq apigen.RejectMemoryRequestObject) (apigen.RejectMemoryResponseObject, error) {
	pr, id, b := principal(ctx), rq.Id, rq.Body
	note := strings.TrimSpace(b.Note)
	if note == "" {
		return nil, &memory.ValidationError{Msg: "a note is required when rejecting, so the author knows what to change"}
	}
	in := memory.ReviewInput{ID: id, Revision: b.Revision, ExpectedStateVersion: b.StateVersion, Note: note}
	if _, err := s.p.o.Memory.Reject(ctx, pr, in); err != nil {
		var c *memory.ConflictError
		if !errors.As(err, &c) || !s.alreadyDecided(ctx, pr, id, in.Revision, "rejected") {
			return nil, err
		}
	}
	return apigen.RejectMemory200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(result(apigen.ActionResultOutcomeRejected, id))}, nil
}

func (s *apiServer) ArchiveMemory(ctx context.Context, rq apigen.ArchiveMemoryRequestObject) (apigen.ArchiveMemoryResponseObject, error) {
	pr, id, b := principal(ctx), rq.Id, rq.Body
	if _, err := s.p.o.Memory.Archive(ctx, pr, memory.ArchiveInput{ID: id, ExpectedStateVersion: b.StateVersion, Reason: strings.TrimSpace(b.Reason)}); err != nil {
		return nil, err
	}
	return apigen.ArchiveMemory200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(result(apigen.ActionResultOutcomeArchived, id))}, nil
}

func (s *apiServer) SupersedeMemory(ctx context.Context, rq apigen.SupersedeMemoryRequestObject) (apigen.SupersedeMemoryResponseObject, error) {
	pr, id, b := principal(ctx), rq.Id, rq.Body
	cur, err := s.p.o.Memory.Get(ctx, pr, id, "")
	if err != nil {
		return nil, err
	}
	_, repl, err := s.p.o.Memory.Supersede(ctx, pr, memory.SupersedeInput{ID: id, ExpectedRevision: b.Revision,
		Reason: strings.TrimSpace(b.Reason), Scope: cur.OriginScope,
		Replacement: memory.CreateInput{Scope: cur.OriginScope, Kind: b.Kind, Title: strings.TrimSpace(b.Title), Content: b.Content,
			Rationale: b.Rationale, SourceURI: strings.TrimSpace(b.SourceUri), ChangeNote: "Replaces " + clip(cur.Title, 80)}})
	if err != nil {
		return nil, err
	}
	return apigen.SupersedeMemory200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(result(apigen.ActionResultOutcomeSuperseded, repl.ID))}, nil
}

func (s *apiServer) PromoteMemory(ctx context.Context, rq apigen.PromoteMemoryRequestObject) (apigen.PromoteMemoryResponseObject, error) {
	pr, id, b := principal(ctx), rq.Id, rq.Body
	if !b.Consent {
		return nil, &memory.ValidationError{Msg: "tick the box to consent to sharing this snapshot with the parent scope's reviewers"}
	}
	pin := memory.PromotionInput{ID: id, Revision: b.Revision, Rationale: strings.TrimSpace(b.PromoteRationale)}
	res, err := s.promote(ctx, pr, pin)
	if err != nil {
		return nil, err
	}
	return apigen.PromoteMemory200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(res)}, nil
}

// doPromote promotes after an approval: a failure the reviewer can retry
// leaves the approval in place and says so.
func (s *apiServer) doPromote(ctx context.Context, pr memory.Principal, pin memory.PromotionInput, afterApprove bool) apigen.ActionResult {
	res, err := s.promote(ctx, pr, pin)
	if err != nil {
		res = result(apigen.ActionResultOutcomeApproved, pin.ID)
		res.Warning = warnPromoteFailed
		if !afterApprove {
			res.Warning = err.Error()
		}
	}
	return res
}

// promote completes the promotion in one step when the viewer holds both
// authorities, and files a request otherwise.
func (s *apiServer) promote(ctx context.Context, pr memory.Principal, pin memory.PromotionInput) (apigen.ActionResult, error) {
	svc := s.p.o.Memory
	fail := func(err error) (apigen.ActionResult, error) {
		if errors.Is(err, memory.ErrNotActive) {
			if res, done := s.alreadyPromoted(ctx, pr, pin.ID); done {
				return res, nil
			}
		}
		return apigen.ActionResult{}, err
	}
	if s.destMaintainer(ctx, pr, pin.ID) {
		if _, err := svc.PromoteDirect(ctx, pr, pin); err != nil {
			// The request exists once submitted; if acceptance was refused
			// (authority changed meanwhile), send the person to it.
			if errors.Is(err, memory.ErrForbidden) || errors.Is(err, memory.ErrNotFound) {
				if req, serr := svc.SubmitPromotion(ctx, pr, pin); serr == nil {
					return promotionResult(apigen.ActionResultOutcomeRequested, req.ID), nil
				}
			}
			return fail(err)
		}
		res := result(apigen.ActionResultOutcomePromoted, pin.ID)
		if m, err := svc.Get(ctx, pr, pin.ID, ""); err == nil && m.SupersededBy != nil {
			res.MemoryId = *m.SupersededBy
		}
		return res, nil
	}
	req, err := svc.SubmitPromotion(ctx, pr, pin)
	if err != nil {
		return fail(err)
	}
	return promotionResult(apigen.ActionResultOutcomeRequested, req.ID), nil
}

// destMaintainer reports, from the database and not from the request,
// whether the viewer also maintains the parent of the memory's scope.
func (s *apiServer) destMaintainer(ctx context.Context, pr memory.Principal, id uuid.UUID) bool {
	svc := s.p.o.Memory
	m, err := svc.Get(ctx, pr, id, "")
	if err != nil {
		return false
	}
	chain, err := svc.VisibleScopes(ctx, pr, m.ScopeID.String())
	if err != nil || len(chain) < 2 {
		return false
	}
	role, _, err := svc.EffectiveRoleOn(ctx, pr, chain[1].ID.String())
	return err == nil && role.AtLeast(memory.RoleMaintainer)
}

// alreadyPromoted handles a double submit: if the memory was just promoted
// (superseded with a replacement the viewer can read), report that.
func (s *apiServer) alreadyPromoted(ctx context.Context, pr memory.Principal, id uuid.UUID) (apigen.ActionResult, bool) {
	m, err := s.p.o.Memory.Get(ctx, pr, id, "")
	if err != nil || m.Status != memory.StatusSuperseded || m.SupersededBy == nil {
		return apigen.ActionResult{}, false
	}
	return result(apigen.ActionResultOutcomePromoted, *m.SupersededBy), true
}

func (s *apiServer) OverrideMemory(ctx context.Context, rq apigen.OverrideMemoryRequestObject) (apigen.OverrideMemoryResponseObject, error) {
	pr, id, b := principal(ctx), rq.Id, rq.Body
	if b.Overridden == uuid.Nil {
		return nil, &memory.ValidationError{Msg: "choose the inherited memory to override"}
	}
	cur, err := s.p.o.Memory.Get(ctx, pr, id, "")
	if err != nil {
		return nil, err
	}
	links := append(append([]uuid.UUID(nil), cur.Overrides...), b.Overridden)
	if slices.Contains(cur.Overrides, b.Overridden) {
		links = cur.Overrides
	}
	if _, err := s.p.o.Memory.Update(ctx, pr, memory.UpdateInput{ID: id, ExpectedRevision: b.Revision, Overrides: &links,
		ChangeNote: "Propose override of memory " + b.Overridden.String()[:8]}); err != nil {
		return nil, err
	}
	return apigen.OverrideMemory200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(result(apigen.ActionResultOutcomeOverride, id))}, nil
}

// ApplyImportSupersession supersedes an imported memory by the memory its
// decision record names, as a maintainer.
func (s *apiServer) ApplyImportSupersession(ctx context.Context, rq apigen.ApplyImportSupersessionRequestObject) (apigen.ApplyImportSupersessionResponseObject, error) {
	m, err := s.p.o.Memory.ApplyDocSupersession(ctx, principal(ctx), rq.Id)
	if err != nil {
		return nil, err
	}
	next := m.ID
	if m.SupersededBy != nil {
		next = *m.SupersededBy
	}
	return apigen.ApplyImportSupersession200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(
		result(apigen.ActionResultOutcomeImportSuperseded, next))}, nil
}

// --- decision imports switch ---------------------------------------------------

func (s *apiServer) docImportsOut(ctx context.Context, pr memory.Principal, pol sourcepolicy.Policy) apigen.DocImports {
	out := apigen.DocImports{Scope: pol.Scope, Mode: pol.Mode, DocImports: pol.DocImports}
	// Only a role on the scope itself, not a cascading one seen as
	// inherited, may change it; the service decides, this only shows it.
	if role, _, err := s.p.o.Memory.EffectiveRoleOn(ctx, pr, pol.Scope); err == nil {
		out.CanChange = role.AtLeast(memory.RoleMaintainer)
	}
	return out
}

func (s *apiServer) GetDocImports(ctx context.Context, rq apigen.GetDocImportsRequestObject) (apigen.GetDocImportsResponseObject, error) {
	if s.p.o.Source == nil {
		return nil, memory.ErrNotFound
	}
	pr := principal(ctx)
	pol, err := s.p.o.Source.Effective(ctx, pr, rq.Params.Scope)
	if err != nil {
		return nil, err
	}
	return apigen.GetDocImports200JSONResponse(s.docImportsOut(ctx, pr, pol)), nil
}

func (s *apiServer) SetDocImports(ctx context.Context, rq apigen.SetDocImportsRequestObject) (apigen.SetDocImportsResponseObject, error) {
	if s.p.o.Source == nil {
		return nil, memory.ErrNotFound
	}
	pr, b := principal(ctx), rq.Body
	pol, err := s.p.o.Source.SetDocImports(ctx, pr, b.Scope, b.Enabled)
	if err != nil {
		return nil, err
	}
	return apigen.SetDocImports200JSONResponse(s.docImportsOut(ctx, pr, pol)), nil
}

func (s *apiServer) GetFindingStyle(ctx context.Context, rq apigen.GetFindingStyleRequestObject) (apigen.GetFindingStyleResponseObject, error) {
	if s.p.o.Findings == nil {
		return nil, memory.ErrNotFound
	}
	pr := principal(ctx)
	st, err := s.p.o.Findings.Style(ctx, pr, rq.Params.Scope)
	if err != nil {
		return nil, err
	}
	return apigen.GetFindingStyle200JSONResponse(s.findingStyleOut(ctx, pr, st)), nil
}

func (s *apiServer) SetFindingStyle(ctx context.Context, rq apigen.SetFindingStyleRequestObject) (apigen.SetFindingStyleResponseObject, error) {
	if s.p.o.Findings == nil {
		return nil, memory.ErrNotFound
	}
	pr, b := principal(ctx), rq.Body
	st, err := s.p.o.Findings.SetStyle(ctx, pr, b.Scope, b.Enabled)
	if err != nil {
		return nil, err
	}
	return apigen.SetFindingStyle200JSONResponse(s.findingStyleOut(ctx, pr, st)), nil
}

func (s *apiServer) findingStyleOut(ctx context.Context, pr memory.Principal, st findings.StyleSetting) apigen.FindingStyle {
	out := apigen.FindingStyle{Scope: st.Scope, Style: st.Style}
	if role, _, err := s.p.o.Memory.EffectiveRoleOn(ctx, pr, st.Scope); err == nil {
		out.CanChange = role.AtLeast(memory.RoleMaintainer)
	}
	return out
}

// --- promotion requests ---------------------------------------------------------

func (s *apiServer) GetPromotion(ctx context.Context, rq apigen.GetPromotionRequestObject) (apigen.GetPromotionResponseObject, error) {
	pr := principal(ctx)
	svc := s.p.o.Memory
	r, err := svc.GetPromotion(ctx, pr, rq.Id)
	if err != nil {
		return nil, err
	}
	out := apigen.GetPromotion200JSONResponse{Request: s.p.promotionOut(r), Members: -1, SourceVisible: r.SourceMemoryID != nil,
		Decided: r.Status != "pending"}
	if role, sc, err := svc.EffectiveRoleOn(ctx, pr, r.DestinationScope.String()); err == nil {
		out.Destination = scopeOut(sc)
		out.DestMaintainer = role.AtLeast(memory.RoleMaintainer)
		if out.DestMaintainer {
			// Membership counts only for those entitled to list members.
			if ms, err := svc.ListMembers(ctx, pr, sc.ID.String()); err == nil {
				out.Members = len(ms)
			}
		}
	}
	sn := r.Snapshot
	out.Findings = findingsOut(secrets.Scan(map[string]string{"title": sn.Title, "content": sn.Content, "rationale": sn.Rationale, "source_uri": sn.SourceURI}))
	return out, nil
}

func (s *apiServer) AcceptPromotion(ctx context.Context, rq apigen.AcceptPromotionRequestObject) (apigen.AcceptPromotionResponseObject, error) {
	note := ""
	if rq.Body != nil {
		note = strings.TrimSpace(rq.Body.Note)
	}
	m, err := s.p.o.Memory.FinalizePromotion(ctx, principal(ctx), rq.Id, note)
	if err != nil {
		return nil, err
	}
	return apigen.AcceptPromotion200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(result(apigen.ActionResultOutcomeAccepted, m.ID))}, nil
}

func (s *apiServer) RejectPromotion(ctx context.Context, rq apigen.RejectPromotionRequestObject) (apigen.RejectPromotionResponseObject, error) {
	if _, err := s.p.o.Memory.RejectPromotion(ctx, principal(ctx), rq.Id); err != nil {
		return nil, err
	}
	return apigen.RejectPromotion200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(promotionResult(apigen.ActionResultOutcomePromotionRejected, rq.Id))}, nil
}

func (s *apiServer) CancelPromotion(ctx context.Context, rq apigen.CancelPromotionRequestObject) (apigen.CancelPromotionResponseObject, error) {
	if _, err := s.p.o.Memory.CancelPromotion(ctx, principal(ctx), rq.Id); err != nil {
		return nil, err
	}
	return apigen.CancelPromotion200JSONResponse{ActionJSONResponse: apigen.ActionJSONResponse(promotionResult(apigen.ActionResultOutcomeCancelled, rq.Id))}, nil
}
