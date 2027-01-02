package server

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Registered scale sets (docs/design/runner-autoscaling.md, decision 9;
// 00550): a scaler registers the scale set it runs and holds it with a
// lease, and demand is split across every live registered scale set of the
// org, whoever runs it.

const (
	scaleSetLease    = 2 * time.Minute
	scaleSetLeaseMin = 30 * time.Second
	scaleSetLeaseMax = time.Hour
)

// leaseWindow is the last time the database couldn't be written, as this
// process saw it: when writes stopped (since) and, once they came back,
// when (resumed). A lease live at since holds until a full lease after
// resumed, so a window doesn't end anyone's lease (hagane_scale_set_live).
type leaseWindow struct {
	mu             sync.Mutex
	since, resumed time.Time
}

// leaseFreeze is the window leases are held through now: frozenAt while
// heartbeats can't be written, and resumedAt for a lease's length after;
// both nil otherwise.
func (s *Server) leaseFreeze() (frozenAt, resumedAt *time.Time) {
	st := s.maintenanceState()
	now := s.now()
	w := &s.leases
	w.mu.Lock()
	defer w.mu.Unlock()
	if st.LeaseFrozen() {
		if w.since.IsZero() || !w.resumed.IsZero() {
			// A new window. The operator's row says when it began, which
			// may be before this process heard: after any drain, during
			// which heartbeats were still written.
			w.since, w.resumed = now, time.Time{}
			if at := st.StartedAt; !at.IsZero() && at.Before(now) {
				if st.DrainUntil.After(at) && st.DrainUntil.Before(now) {
					at = st.DrainUntil
				}
				w.since = at
			}
		}
		since := w.since
		return &since, nil
	}
	if w.since.IsZero() {
		return nil, nil
	}
	if w.resumed.IsZero() {
		w.resumed = now
	}
	if now.Sub(w.resumed) >= scaleSetLeaseMax {
		w.since, w.resumed = time.Time{}, time.Time{}
		return nil, nil
	}
	since, resumed := w.since, w.resumed
	return &since, &resumed
}

func leaseFrozen(ctx context.Context) bool { v, _ := ctx.Value(leaseFrozenKey).(bool); return v }

func scaleSetAPI(r db.RunnerScaleSetsRow, l layer, frozen bool) api.RunnerScaleSet {
	out := api.RunnerScaleSet{Id: r.ID, Name: r.Name, Scope: api.ScaleSetScopeOrg, Class: api.RunnerClass(r.Class),
		Labels: r.Labels, LeaseSeconds: int(r.LeaseSeconds), LeaseExpiresAt: r.LeaseExpiresAt, Live: r.Live,
		LeaseFrozen: frozen, HeartbeatAt: r.HeartbeatAt, Manager: r.Manager, CredentialName: r.CredentialName,
		ManagedByYou: r.ManagedByCaller, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if l.rid != nil {
		out.Scope = api.ScaleSetScopeRepo
	}
	if out.Labels == nil {
		out.Labels = []string{}
	}
	return out
}

// scaleSets are the scope's registered scale sets, by name (at most 500).
func (s *Server) scaleSets(ctx context.Context, l layer) ([]api.RunnerScaleSet, error) {
	org, repo := scopeArgs(l)
	frozenAt, resumedAt := s.leaseFreeze()
	rows, err := q(ctx).RunnerScaleSets(ctx, db.RunnerScaleSetsParams{Org: org, Repo: repo, At: s.now(),
		FrozenAt: frozenAt, ResumedAt: resumedAt})
	if err != nil {
		return nil, internalError(err)
	}
	frozen := s.maintenanceState().LeaseFrozen()
	out := make([]api.RunnerScaleSet, 0, len(rows))
	for _, r := range rows {
		out = append(out, scaleSetAPI(r, l, frozen))
	}
	return out, nil
}

// scaleSet is one of the scope's registered scale sets, by id or by name.
func (s *Server) scaleSet(ctx context.Context, l layer, id int64, name string) (api.RunnerScaleSet, bool, error) {
	all, err := s.scaleSets(ctx, l)
	if err != nil {
		return api.RunnerScaleSet{}, false, err
	}
	i := slices.IndexFunc(all, func(x api.RunnerScaleSet) bool { return (id != 0 && x.Id == id) || (name != "" && x.Name == name) })
	if i < 0 {
		return api.RunnerScaleSet{}, false, nil
	}
	return all[i], true, nil
}

func leaseSeconds(n int, def time.Duration) (time.Duration, error) {
	if n == 0 {
		return def, nil
	}
	d := time.Duration(n) * time.Second
	if d < scaleSetLeaseMin || d > scaleSetLeaseMax {
		return 0, invalid("lease_seconds", "from 30 seconds to an hour")
	}
	return d, nil
}

func (s *Server) registerScaleSet(ctx context.Context, l layer, body *api.RegisterRunnerScaleSet) (api.RunnerScaleSet, bool, error) {
	if body == nil {
		return api.RunnerScaleSet{}, false, invalid("name", "required")
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 253 {
		return api.RunnerScaleSet{}, false, invalid("name", "1 to 253 characters")
	}
	class := body.Class
	if class == "" {
		class = api.RunnerStandard
	}
	if !class.Valid() {
		return api.RunnerScaleSet{}, false, invalid("class", "standard or agent")
	}
	labels := demandLabels(body.Labels)
	if len(labels) == 0 || len(body.Labels) > 64 {
		return api.RunnerScaleSet{}, false, invalid("labels", "1 to 64 labels")
	}
	for _, n := range labels {
		if len(n) > 255 {
			return api.RunnerScaleSet{}, false, invalid("labels", "a label's name is at most 255 characters")
		}
	}
	slices.Sort(labels)
	lease, err := leaseSeconds(body.LeaseSeconds, scaleSetLease)
	if err != nil {
		return api.RunnerScaleSet{}, false, err
	}
	org, repo := scopeArgs(l)
	frozenAt, resumedAt := s.leaseFreeze()
	r, err := q(ctx).RegisterScaleSet(ctx, db.RegisterScaleSetParams{Org: org, Repo: repo, Name: name, Class: string(class),
		Labels: labels, Lease: int32(lease / time.Second), At: s.now(), FrozenAt: frozenAt, ResumedAt: resumedAt}) // #nosec G115 -- leaseSeconds keeps lease between 30 seconds and an hour
	if err != nil {
		return api.RunnerScaleSet{}, false, internalError(err)
	}
	switch r.Outcome {
	case "missing":
		return api.RunnerScaleSet{}, false, notFound()
	case "too_many":
		return api.RunnerScaleSet{}, false, problem(http.StatusConflict, "too_many_scale_sets",
			"The scope has 500 registered scale sets; remove some first.")
	}
	out, ok, err := s.scaleSet(ctx, l, r.ID, "")
	if err != nil {
		return api.RunnerScaleSet{}, false, err
	}
	if !ok {
		return api.RunnerScaleSet{}, false, notFound()
	}
	if r.Outcome == "taken" {
		return api.RunnerScaleSet{}, false, problem(http.StatusConflict, "taken", fmt.Sprintf(
			"A scale set named %q is registered here by another credential (%s), and its lease holds until %s. "+
				"Give this one another name, or remove that one if its scaler is gone.",
			name, cmp.Or(out.Manager, "a principal that is gone"), out.LeaseExpiresAt.UTC().Format(time.RFC3339)))
	}
	st := stateFrom(ctx)
	if r.Outcome == "renewed" {
		// Nothing an auditor needs changed: a lease renewed.
		st.replayed = true
	}
	st.resource = fmt.Sprintf("runner_scale_set:%d", r.ID)
	st.detail = map[string]any{"scale_set_id": r.ID, "name": name, "class": class, "labels": labels, "scope": l.level,
		"lease_seconds": int(lease / time.Second), "outcome": r.Outcome}
	if r.Outcome == "taken_over" && r.Previous != uuid.Nil {
		st.detail["previous_manager"] = r.Previous
	}
	return out, r.Outcome == "created", nil
}

func (s *Server) heartbeatScaleSet(ctx context.Context, l layer, id int64, body *api.RunnerScaleSetHeartbeat) (api.RunnerScaleSet, error) {
	var n int
	if body != nil {
		n = body.LeaseSeconds
	}
	lease, err := leaseSeconds(n, 0)
	if err != nil {
		return api.RunnerScaleSet{}, err
	}
	org, repo := scopeArgs(l)
	st := stateFrom(ctx)
	var outcome string
	if leaseFrozen(ctx) {
		// Nothing can be written: the lease holds through the window
		// (leaseFreeze), so the heartbeat is only checked.
		outcome, err = q(ctx).ScaleSetCheck(ctx, db.ScaleSetCheckParams{Org: org, Repo: repo, ID: id})
		if outcome == "ok" {
			outcome = "renewed"
		}
	} else {
		var l32 *int32
		if lease > 0 {
			v := int32(lease / time.Second) // #nosec G115 -- leaseSeconds keeps lease between 30 seconds and an hour
			l32 = &v
		}
		frozenAt, resumedAt := s.leaseFreeze()
		outcome, err = q(ctx).ScaleSetHeartbeat(ctx, db.ScaleSetHeartbeatParams{Org: org, Repo: repo, ID: id, Lease: l32,
			At: s.now(), FrozenAt: frozenAt, ResumedAt: resumedAt})
	}
	if err != nil {
		return api.RunnerScaleSet{}, internalError(err)
	}
	switch outcome {
	case "missing":
		return api.RunnerScaleSet{}, notFound()
	case "not_manager":
		return api.RunnerScaleSet{}, problem(http.StatusConflict, "not_manager",
			"Another credential manages this scale set: it took the name over once this one's lease ran out, "+
				"or registered it. Register a scale set again to take it over when its lease runs out.")
	}
	out, ok, err := s.scaleSet(ctx, l, id, "")
	if err != nil {
		return api.RunnerScaleSet{}, err
	}
	if !ok {
		return api.RunnerScaleSet{}, notFound()
	}
	if outcome == "renewed" {
		st.replayed = true
	}
	st.resource = fmt.Sprintf("runner_scale_set:%d", id)
	st.detail = map[string]any{"scale_set_id": id, "name": out.Name, "scope": l.level}
	return out, nil
}

func (s *Server) deleteScaleSet(ctx context.Context, l layer, id int64) error {
	org, repo := scopeArgs(l)
	rows, err := q(ctx).DeleteScaleSet(ctx, db.DeleteScaleSetParams{Org: org, Repo: repo, ID: id})
	if err != nil {
		return internalError(err)
	}
	if len(rows) == 0 {
		return notFound()
	}
	st := stateFrom(ctx)
	st.resource = fmt.Sprintf("runner_scale_set:%d", id)
	// deregistered: its scaler removed it; otherwise an admin did.
	st.detail = map[string]any{"scale_set_id": id, "name": rows[0].Name, "scope": l.level, "deregistered": rows[0].Managed}
	return nil
}

func (s *Server) ListOrgRunnerScaleSets(ctx context.Context, req api.ListOrgRunnerScaleSetsRequestObject) (api.ListOrgRunnerScaleSetsResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	items, err := s.scaleSets(ctx, l)
	if err != nil {
		return nil, err
	}
	return api.ListOrgRunnerScaleSets200JSONResponse{Items: items}, nil
}

func (s *Server) ListRepoRunnerScaleSets(ctx context.Context, req api.ListRepoRunnerScaleSetsRequestObject) (api.ListRepoRunnerScaleSetsResponseObject, error) {
	items, err := s.scaleSets(ctx, s.repoLayer(ctx))
	if err != nil {
		return nil, err
	}
	return api.ListRepoRunnerScaleSets200JSONResponse{Items: items}, nil
}

func (s *Server) RegisterOrgRunnerScaleSet(ctx context.Context, req api.RegisterOrgRunnerScaleSetRequestObject) (api.RegisterOrgRunnerScaleSetResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, created, err := s.registerScaleSet(ctx, l, req.Body)
	switch {
	case err != nil:
		return nil, err
	case created:
		return api.RegisterOrgRunnerScaleSet201JSONResponse(out), nil
	}
	return api.RegisterOrgRunnerScaleSet200JSONResponse(out), nil
}

func (s *Server) RegisterRepoRunnerScaleSet(ctx context.Context, req api.RegisterRepoRunnerScaleSetRequestObject) (api.RegisterRepoRunnerScaleSetResponseObject, error) {
	out, created, err := s.registerScaleSet(ctx, s.repoLayer(ctx), req.Body)
	switch {
	case err != nil:
		return nil, err
	case created:
		return api.RegisterRepoRunnerScaleSet201JSONResponse(out), nil
	}
	return api.RegisterRepoRunnerScaleSet200JSONResponse(out), nil
}

func (s *Server) HeartbeatOrgRunnerScaleSet(ctx context.Context, req api.HeartbeatOrgRunnerScaleSetRequestObject) (api.HeartbeatOrgRunnerScaleSetResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	out, err := s.heartbeatScaleSet(ctx, l, req.ScaleSetId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.HeartbeatOrgRunnerScaleSet200JSONResponse(out), nil
}

func (s *Server) HeartbeatRepoRunnerScaleSet(ctx context.Context, req api.HeartbeatRepoRunnerScaleSetRequestObject) (api.HeartbeatRepoRunnerScaleSetResponseObject, error) {
	out, err := s.heartbeatScaleSet(ctx, s.repoLayer(ctx), req.ScaleSetId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.HeartbeatRepoRunnerScaleSet200JSONResponse(out), nil
}

func (s *Server) DeleteOrgRunnerScaleSet(ctx context.Context, req api.DeleteOrgRunnerScaleSetRequestObject) (api.DeleteOrgRunnerScaleSetResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteScaleSet(ctx, l, req.ScaleSetId); err != nil {
		return nil, err
	}
	return api.DeleteOrgRunnerScaleSet204Response{}, nil
}

func (s *Server) DeleteRepoRunnerScaleSet(ctx context.Context, req api.DeleteRepoRunnerScaleSetRequestObject) (api.DeleteRepoRunnerScaleSetResponseObject, error) {
	if err := s.deleteScaleSet(ctx, s.repoLayer(ctx), req.ScaleSetId); err != nil {
		return nil, err
	}
	return api.DeleteRepoRunnerScaleSet204Response{}, nil
}
