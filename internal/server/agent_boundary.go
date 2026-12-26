package server

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/detect"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/taint"
)

type taintState = taint.State

// The agents' trust boundary (security-signals.md §6). For each run (its
// credential: agents' carry one per run, and an outside agent's is shared
// by its sessions, so theirs is per agent) the taint store keeps whether
// it has read untrusted content and whose non-public data it has read.
// A run with both may not write where more people would see it than
// could read that data; and a run without a declared repo list may not
// touch more than agent-fan-out's threshold of repos. Either refusal is a
// 403 with an approval its person can give for that one call, an audit
// record and a finding.

const (
	ruleTrustBoundary = "agent-trust-boundary"
	ruleFanOut        = "agent-fan-out"
)

// secretPerms are reads whose results are an owner's secrets even in a
// public repo.
var secretPerms = map[string]bool{"repo.secretalerts.read": true, "repo.findings.read": true}

// boundaryRules caches every enterprise's settings for the two rules, a
// minute at a time; a change made through this process drops it.
type boundaryRules struct {
	mu   sync.Mutex
	at   time.Time
	sets map[uuid.UUID]map[string]detect.Settings
	// runs are credentials' runs, which never change once minted.
	runs map[string]string
}

// runKey is the run an agent's call belongs to: its credential's run
// when it was minted for one (credentials.run: Hagane's agents' runs, and
// an outside agent's wag:<agent>, which keeps its run across its renewed
// credentials); else the credential; else the agent.
func (s *Server) runKey(ctx context.Context, p *Principal, cred *Credential) string {
	if cred == nil {
		return "principal:" + p.ID
	}
	b := &s.boundaries
	b.mu.Lock()
	run, ok := b.runs[cred.ID]
	b.mu.Unlock()
	if !ok {
		var err error
		run, err = s.store.Queries().CredentialRun(ctx, uuid.MustParse(cred.ID))
		if err != nil {
			slog.WarnContext(ctx, "trust boundary: read the credential's run", "err", err)
			return "credential:" + cred.ID
		}
		b.mu.Lock()
		if b.runs == nil || len(b.runs) > 100_000 {
			b.runs = map[string]string{}
		}
		b.runs[cred.ID] = run
		b.mu.Unlock()
	}
	if run == "" {
		return "credential:" + cred.ID
	}
	return "run:" + p.ID + ":" + run
}

func (s *Server) boundarySettings(ctx context.Context, eid uuid.UUID, rule string) detect.Settings {
	b := &s.boundaries
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sets == nil || time.Since(b.at) > time.Minute {
		rows, err := s.store.Queries().SecurityRuleSettingsAll(ctx)
		if err != nil {
			slog.WarnContext(ctx, "trust boundary: read the rules' settings", "err", err)
			if b.sets == nil {
				return detect.Settings{}
			}
		} else {
			sets := map[uuid.UUID]map[string]detect.Settings{}
			for _, r := range rows {
				if r.RuleID != ruleTrustBoundary && r.RuleID != ruleFanOut {
					continue
				}
				set := detect.Settings{Mode: detect.Mode(r.Mode), Exclusions: map[uuid.UUID]bool{}}
				for _, t := range r.Thresholds {
					set.Thresholds = append(set.Thresholds, int(t))
				}
				for _, p := range r.Exclusions {
					set.Exclusions[p] = true
				}
				if sets[r.EnterpriseID] == nil {
					sets[r.EnterpriseID] = map[string]detect.Settings{}
				}
				sets[r.EnterpriseID][r.RuleID] = set
			}
			b.sets, b.at = sets, time.Now()
		}
	}
	return b.sets[eid][rule]
}

func (s *Server) forgetBoundarySettings() {
	s.boundaries.mu.Lock()
	s.boundaries.sets = nil
	s.boundaries.mu.Unlock()
}

// boundary runs an agent's call (next) inside the trust boundary. A call
// repeated with the approval a refusal gave (Approval-Id) is let through;
// x-agent approve's calls have their own approval and are only counted.
func (s *Server) boundary(ctx context.Context, r *http.Request, req any, meta specmeta.Operation, p *Principal,
	next func(context.Context) (any, error)) (any, error) {
	if s.taint == nil {
		return next(ctx)
	}
	cred := credentialFrom(ctx)
	run := s.runKey(ctx, p, cred)
	eid, agent := uuid.MustParse(p.Enterprise), uuid.MustParse(p.ID)
	repo, _ := ctx.Value(repoKey).(*repoRow)
	repoID := uuid.Nil
	if repo != nil {
		repoID = uuid.MustParse(repo.ID)
	}
	tbRule, _ := detect.Builtin(ruleTrustBoundary)
	foRule, _ := detect.Builtin(ruleFanOut)
	tbSet, foSet := s.boundarySettings(ctx, eid, ruleTrustBoundary), s.boundarySettings(ctx, eid, ruleFanOut)
	tbMode, foMode := tbRule.ModeOf(tbSet), foRule.ModeOf(foSet)

	approvalID := r.Header.Get("Approval-Id")
	checked := meta.Agent == "allow" && approvalID == ""
	limit := 0
	if checked && repo != nil && foMode != detect.Off && !foSet.Exclusions[agent] && (cred == nil || len(cred.Repos) == 0) {
		limit = foRule.ThresholdOf(0, foSet)
	}
	st, fanned, err := s.taint.Enter(ctx, run, agent, repoID, limit)
	if err != nil {
		// Without the run's state there is nothing to check against: the
		// call is refused, never let through unchecked.
		return nil, boundaryUnavailable(ctx, err)
	}
	digest, body := requestDigest(meta.ID, r, req)

	if meta.Agent == "allow" && approvalID != "" {
		a, err := s.useApproval(ctx, approvalID, p, digest)
		if err != nil {
			return nil, err
		}
		ctx = context.WithValue(ctx, approvalKey, a)
		if repo != nil {
			if _, _, err := s.taint.Enter(ctx, run, agent, repoID, 0); err != nil { // the approved repo counts from now
				return nil, boundaryUnavailable(ctx, err)
			}
		}
	}

	if fanned {
		detail := map[string]any{"operation": meta.ID, "target": repo.Owner + "/" + repo.Name, "repos": st.Repos, "threshold": limit}
		if foMode == detect.Enforce {
			return nil, s.refuseAgent(ctx, r, meta, p, run, foRule, "security.refused.fan_out", "agent_fan_out", digest, body, detail,
				"This run has called "+itoa(st.Repos)+" repos, the most a run that didn't name its repos may; "+
					"its person can approve this call (approval_id), and the agent repeats it.")
		}
		s.noticeAgent(ctx, r, p, foRule, run, detail)
	}

	write := r.Method != http.MethodGet && r.Method != http.MethodHead
	if write && checked && st.Untrusted != "" && len(st.Private) > 0 && tbMode != detect.Off && !tbSet.Exclusions[agent] {
		if target, wide := audience(ctx, r, meta, repo, body, st.Private); wide {
			read := make([]string, 0, len(st.Private))
			for _, what := range st.Private {
				read = append(read, what)
			}
			sort.Strings(read)
			detail := map[string]any{"operation": meta.ID, "target": target, "untrusted": st.Untrusted, "private": read}
			if tbMode == detect.Enforce {
				return nil, s.refuseAgent(ctx, r, meta, p, run, tbRule, "security.refused.trust_boundary", "trust_boundary", digest, body, detail,
					"This run read untrusted content ("+st.Untrusted+") and non-public data ("+strings.Join(read, ", ")+
						"), so it may not write to "+target+", where more people would see it. Its person can approve this call "+
						"(approval_id), and the agent repeats it.")
			}
			s.noticeAgent(ctx, r, p, tbRule, run, detail)
		}
	}

	resp, err := next(ctx)
	if err == nil && !write && repo != nil {
		// What the read gave the agent is recorded before it has it: a
		// read that can't be recorded isn't answered.
		if err := s.markRead(ctx, run, meta, p, repo, st); err != nil {
			return nil, boundaryUnavailable(ctx, err)
		}
	}
	return resp, err
}

// boundaryUnavailable is the 503 for a call whose run's state can't be
// read or written.
func boundaryUnavailable(ctx context.Context, err error) error {
	slog.ErrorContext(ctx, "trust boundary: the run's state", "err", err)
	metrics.SecurityRefused("trust_boundary_unavailable")
	return problem(http.StatusServiceUnavailable, "trust_boundary_unavailable",
		"The trust boundary can't read or record this agent run's state just now; try again.")
}

// markRead adds what a successful read of repo tells the run's state.
func (s *Server) markRead(ctx context.Context, run string, meta specmeta.Operation, p *Principal, repo *repoRow, st taintState) error {
	name := repo.Owner + "/" + repo.Name
	owner := uuid.Nil
	if _, seen := st.Private[repo.OrgID]; !seen && (repo.Visibility != "public" || secretPerms[meta.Permission]) {
		owner = uuid.MustParse(repo.OrgID)
	}
	why := ""
	if meta.Taint == "untrusted" && st.Untrusted == "" {
		// Untrusted: written by people outside the agent's person's
		// orgs, which a repo of another org can have; the person's own
		// orgs' repos are written by their members.
		member, err := q(ctx).IsOrgMember(ctx, db.IsOrgMemberParams{PrincipalID: uuid.MustParse(p.OnBehalfOf), OrgID: uuid.MustParse(repo.OrgID)})
		if err != nil || !member {
			why = name + " (" + meta.ID + ")"
		}
	}
	if owner == uuid.Nil && why == "" {
		return nil
	}
	return s.taint.Mark(ctx, run, uuid.MustParse(p.ID), why, owner, name)
}

// audience is what a write reaches, and whether that is wider than the
// owners whose data the run read: anything but a private repo (or org)
// of the one owner it read, or a change of visibility away from private.
func audience(ctx context.Context, r *http.Request, meta specmeta.Operation, repo *repoRow, body map[string]any,
	private map[string]string) (string, bool) {
	vis, _ := body["visibility"].(string)
	narrow := func(owner string) bool {
		for o := range private {
			if o != owner {
				return false
			}
		}
		return vis == "" || vis == "private"
	}
	switch {
	case repo != nil:
		return repo.Owner + "/" + repo.Name, repo.Visibility != "private" || !narrow(repo.OrgID)
	case meta.Resource == "org":
		oid, _ := ctx.Value(orgIDKey).(uuid.UUID)
		return r.PathValue("org"), oid == uuid.Nil || !narrow(oid.String())
	case meta.Resource == "self":
		return "", false
	}
	return meta.Resource + " " + r.URL.Path, true
}

// refuseAgent records a refused call apart from its request, which rolls
// back: the approval for it, the audit record and the finding (which
// tells the agent's person). It returns the 403.
func (s *Server) refuseAgent(ctx context.Context, r *http.Request, meta specmeta.Operation, p *Principal, run string, rule *detect.Rule,
	event, code, digest string, body, detail map[string]any, msg string) error {
	metrics.SecurityRefused(code)
	prob := problem(http.StatusForbidden, code, msg)
	ctx = context.WithoutCancel(ctx)
	cred := credentialFrom(ctx)
	var cid, oid *uuid.UUID
	if cred != nil {
		id := uuid.MustParse(cred.ID)
		cid = &id
	}
	if repo, ok := ctx.Value(repoKey).(*repoRow); ok {
		id := uuid.MustParse(repo.OrgID)
		oid = &id
	} else if id, ok := ctx.Value(orgIDKey).(uuid.UUID); ok {
		oid = &id
	}
	path := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	det, _ := json.Marshal(detail)
	now := s.now()
	qs := s.store.Queries()
	aid, err := qs.AgentRefused(ctx, db.AgentRefusedParams{Principal: uuid.MustParse(p.ID), Credential: cid, Org: oid, Event: event,
		Op: meta.ID, Method: r.Method, Path: path, Body: raw, Digest: digest, Approve: true, Detail: det,
		Ip: sourceIP(r), UserAgent: r.UserAgent(), At: now, Expires: now.Add(approvalTTL)})
	if err != nil {
		slog.ErrorContext(ctx, "trust boundary: record a refusal", "err", err)
	} else if aid != uuid.Nil {
		prob.ApprovalID = aid.String()
		detail["approval_id"] = prob.ApprovalID
	}
	s.raiseBoundary(ctx, r, p, rule, detect.Enforce, run, cid, oid, detail)
	return prob
}

// noticeAgent is a notify-mode boundary's finding, once an hour a run.
func (s *Server) noticeAgent(ctx context.Context, r *http.Request, p *Principal, rule *detect.Rule, run string, detail map[string]any) {
	if first, _ := s.onceAnHour(ctx, rule.ID, run); !first {
		return
	}
	var cid, oid *uuid.UUID
	if cred := credentialFrom(ctx); cred != nil {
		id := uuid.MustParse(cred.ID)
		cid = &id
	}
	if repo, ok := ctx.Value(repoKey).(*repoRow); ok {
		id := uuid.MustParse(repo.OrgID)
		oid = &id
	}
	s.raiseBoundary(context.WithoutCancel(ctx), r, p, rule, detect.Notify, run, cid, oid, detail)
}

func (s *Server) raiseBoundary(ctx context.Context, r *http.Request, p *Principal, rule *detect.Rule, mode detect.Mode,
	run string, cid, oid *uuid.UUID, detail map[string]any) {
	agent := uuid.MustParse(p.ID)
	group := run // one finding a run, across its credentials
	summary, _ := json.Marshal(detail)
	row, err := s.store.Queries().RaiseFinding(ctx, db.RaiseFindingParams{EnterpriseID: uuid.MustParse(p.Enterprise), OrgID: oid,
		Rule: rule.ID, Severity: rule.Severity, GroupKey: group, Mode: string(mode), PrincipalID: &agent, CredentialID: cid,
		SourceIp: sourceIP(r), Win: pgtype.Interval{Microseconds: (24 * time.Hour).Microseconds(), Valid: true}, At: s.now(),
		Count: 1, Signals: []int64{}, Summary: summary})
	if err != nil {
		slog.ErrorContext(ctx, "trust boundary: raise the finding", "rule", rule.ID, "err", err)
		return
	}
	if row.Raised {
		metrics.FindingRaised(rule.ID, rule.Severity)
	}
	if mode == detect.Enforce && row.ID != uuid.Nil {
		if err := s.store.Queries().FindingResponse(ctx, db.FindingResponseParams{ID: row.ID, Response: "refused"}); err != nil {
			slog.ErrorContext(ctx, "trust boundary: the finding's response", "err", err)
		}
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }
