package server

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Actions runners (S4 A1): registration tokens, and the runners they made,
// at repo and org scope.

const (
	runnerTokenTTL    = time.Hour
	runnerTokenMaxTTL = 7 * 24 * time.Hour
	// runnerOnline is how recently a runner must have asked for work to be
	// idle rather than offline; they poll every few seconds.
	runnerOnline = time.Minute
)

func (s *Server) runnerAt(ctx context.Context, org string) (layer, error) {
	if org == "" {
		return s.repoLayer(ctx), nil
	}
	return orgLayer(ctx, org)
}

func (s *Server) createRunnerToken(ctx context.Context, l layer, body *api.CreateRunnerToken) (api.RunnerToken, error) {
	class := api.RunnerStandard
	ttl := runnerTokenTTL
	if body != nil {
		if body.Class != "" {
			class = body.Class
		}
		if body.ExpiresIn != 0 {
			ttl = time.Duration(body.ExpiresIn) * time.Second
		}
	}
	if !class.Valid() {
		return api.RunnerToken{}, invalid("class", "standard or agent")
	}
	if ttl < time.Minute || ttl > runnerTokenMaxTTL {
		return api.RunnerToken{}, invalid("expires_in", "from 60 seconds to a week")
	}
	tok, hash := actions.NewRegistrationToken()
	now := s.now()
	exp := now.Add(ttl)
	p := db.CreateRunnerTokenParams{Class: string(class), Hash: hash, Now: now, Expires: exp}
	if l.rid != nil {
		p.Repo = l.rid
	} else {
		p.Org = l.oid
	}
	id, err := q(ctx).CreateRunnerToken(ctx, p)
	switch {
	case store.IsCode(err, "42501"):
		return api.RunnerToken{}, notFound()
	case err != nil:
		return api.RunnerToken{}, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "runner_token:" + id.String()
	st.detail = map[string]any{"token_id": id, "class": class, "scope": l.level, "expires_at": exp}
	return api.RunnerToken{Token: tok, Class: class, ExpiresAt: exp}, nil
}

func (s *Server) runnerAPI(r db.ListRepoRunnersRow) api.Runner {
	out := api.Runner{Id: r.ID, Name: r.Name, Class: api.RunnerClass(r.Class), Labels: r.Labels, Version: r.Version,
		Ephemeral: r.Ephemeral, Jit: r.Jit, CreatedAt: r.CreatedAt, Scope: api.RunnerScopeEnterprise, Status: api.RunnerOffline}
	switch {
	case r.RepoID != nil:
		out.Scope = api.RunnerScopeRepo
	case r.OrgID != nil:
		out.Scope = api.RunnerScopeOrg
	}
	if r.LastSeenAt != nil {
		out.LastSeenAt = *r.LastSeenAt
		if s.now().Sub(*r.LastSeenAt) < runnerOnline {
			out.Status = api.RunnerIdle
		}
	}
	if r.Busy && out.Status == api.RunnerIdle {
		out.Status = api.RunnerActive
	}
	if out.Labels == nil {
		out.Labels = []string{}
	}
	return out
}

func (s *Server) listRunners(ctx context.Context, l layer, cursor api.CursorParam, limit api.LimitParam) (api.RunnerPage, error) {
	c, err := cursorOr(cursor)
	if err != nil {
		return api.RunnerPage{}, err
	}
	var after int64
	if c != "" {
		if after, err = strconv.ParseInt(c, 10, 64); err != nil {
			return api.RunnerPage{}, invalid("cursor", "not a cursor this list gave")
		}
	}
	n := limitOr(limit)
	var rows []db.ListRepoRunnersRow
	if l.rid != nil {
		rows, err = q(ctx).ListRepoRunners(ctx, db.ListRepoRunnersParams{Repo: *l.rid, After: after, Lim: int32(n + 1)}) // #nosec G115 -- n is at most 100, the limit parameter's maximum
	} else {
		var org []db.ListOrgRunnersRow
		org, err = q(ctx).ListOrgRunners(ctx, db.ListOrgRunnersParams{Org: *l.oid, After: after, Lim: int32(n + 1)}) // #nosec G115 -- n is at most 100, the limit parameter's maximum
		for _, r := range org {
			rows = append(rows, db.ListRepoRunnersRow(r))
		}
	}
	if err != nil {
		return api.RunnerPage{}, internalError(err)
	}
	page := api.RunnerPage{Items: []api.Runner{}}
	for i, r := range rows {
		if i == n {
			page.NextCursor = encodeCursor(strconv.FormatInt(rows[i-1].ID, 10))
			break
		}
		page.Items = append(page.Items, s.runnerAPI(r))
	}
	return page, nil
}

func (s *Server) deleteRunner(ctx context.Context, l layer, id int64, ifIdle bool) error {
	var ok bool
	var err error
	if ifIdle {
		p := db.DeleteIdleRunnerParams{Runner: id, Now: s.now()}
		if l.rid != nil {
			p.Repo = l.rid
		} else {
			p.Org = l.oid
		}
		var res string
		res, err = q(ctx).DeleteIdleRunner(ctx, p)
		if res == "busy" {
			return problem(http.StatusConflict, "runner_busy", "The runner is running a task, so it wasn't removed.")
		}
		ok = res == "removed"
	} else {
		p := db.DeleteRunnerParams{Runner: id, Now: s.now()}
		if l.rid != nil {
			p.Repo = l.rid
		} else {
			p.Org = l.oid
		}
		ok, err = q(ctx).DeleteRunner(ctx, p)
	}
	if err != nil {
		return internalError(err)
	}
	if !ok {
		return notFound()
	}
	st := stateFrom(ctx)
	st.resource = "runner:" + strconv.FormatInt(id, 10)
	st.detail = map[string]any{"runner_id": id, "scope": l.level, "if_idle": ifIdle}
	return nil
}

func (s *Server) ListRepoRunners(ctx context.Context, req api.ListRepoRunnersRequestObject) (api.ListRepoRunnersResponseObject, error) {
	p, err := s.listRunners(ctx, s.repoLayer(ctx), req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListRepoRunners200JSONResponse(p), nil
}

func (s *Server) ListOrgRunners(ctx context.Context, req api.ListOrgRunnersRequestObject) (api.ListOrgRunnersResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := s.listRunners(ctx, l, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgRunners200JSONResponse(p), nil
}

func (s *Server) CreateRepoRunnerToken(ctx context.Context, req api.CreateRepoRunnerTokenRequestObject) (api.CreateRepoRunnerTokenResponseObject, error) {
	t, err := s.createRunnerToken(ctx, s.repoLayer(ctx), req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateRepoRunnerToken201JSONResponse(t), nil
}

func (s *Server) CreateOrgRunnerToken(ctx context.Context, req api.CreateOrgRunnerTokenRequestObject) (api.CreateOrgRunnerTokenResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	t, err := s.createRunnerToken(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgRunnerToken201JSONResponse(t), nil
}

func (s *Server) DeleteRepoRunner(ctx context.Context, req api.DeleteRepoRunnerRequestObject) (api.DeleteRepoRunnerResponseObject, error) {
	if err := s.deleteRunner(ctx, s.repoLayer(ctx), req.RunnerId, req.Params.IfIdle); err != nil {
		return nil, err
	}
	return api.DeleteRepoRunner204Response{}, nil
}

func (s *Server) DeleteOrgRunner(ctx context.Context, req api.DeleteOrgRunnerRequestObject) (api.DeleteOrgRunnerResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteRunner(ctx, l, req.RunnerId, req.Params.IfIdle); err != nil {
		return nil, err
	}
	return api.DeleteOrgRunner204Response{}, nil
}

// Autoscaling (docs/design/runner-autoscaling.md): a scope's demand, and
// one-job runners made just in time by a scaler.

const (
	jitStartWithin    = 10 * time.Minute
	jitStartWithinMax = 24 * time.Hour
)

// demandLabels are a demand query's labels as runs-on names them: the part
// before any colon, deduplicated; nil (every job) when there are none.
func demandLabels(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := map[string]bool{}
	out := []string{}
	for _, l := range in {
		name, _, _ := strings.Cut(l, ":")
		if name = strings.TrimSpace(name); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// runnerDemand is the scope's demand for runners of class with labels; for
// the registered scale set named scaleSet, by its own class and labels,
// split across the live registered scale sets (runner_scale_sets.go).
func (s *Server) runnerDemand(ctx context.Context, l layer, class api.RunnerClass, labels []string,
	scaleSet string) (api.RunnerDemand, error) {
	names := demandLabels(labels)
	var self *api.RunnerScaleSet
	if scaleSet = strings.TrimSpace(scaleSet); scaleSet != "" {
		x, ok, err := s.scaleSet(ctx, l, 0, scaleSet)
		if err != nil {
			return api.RunnerDemand{}, err
		}
		if !ok {
			return api.RunnerDemand{}, problem(http.StatusConflict, "not_registered",
				"No scale set of that name is registered here; register it first (registerOrgRunnerScaleSet).")
		}
		if !x.ManagedByYou {
			// Its share is its scaler's: another reading it would scale
			// for the same jobs.
			return api.RunnerDemand{}, problem(http.StatusConflict, "not_manager",
				"Another credential manages that scale set; ask for the one this scaler registered.")
		}
		if class != "" && class != x.Class {
			return api.RunnerDemand{}, invalid("class", "the scale set's class is "+string(x.Class))
		}
		if names != nil {
			given := slices.Clone(names)
			slices.Sort(given)
			if !slices.Equal(given, x.Labels) {
				return api.RunnerDemand{}, invalid("label", "the scale set's labels are "+strings.Join(x.Labels, ", ")+
					"; register it again to change them")
			}
		}
		class, names, self = x.Class, x.Labels, &x
	}
	if class == "" {
		class = api.RunnerStandard
	}
	if !class.Valid() {
		return api.RunnerDemand{}, invalid("class", "standard or agent")
	}
	frozenAt, resumedAt := s.leaseFreeze()
	dp := db.RunnerDemandParams{Class: string(class), Labels: names, At: s.now(), FrozenAt: frozenAt, ResumedAt: resumedAt}
	if self != nil {
		dp.ScaleSet = &self.Id
	}
	sp := db.RunnerSupplyParams{Class: string(class), Labels: names, OnlineSince: s.now().Add(-runnerOnline)}
	if l.rid != nil {
		dp.Repo, sp.Repo = l.rid, l.rid
	} else {
		dp.Org, sp.Org = l.oid, l.oid
	}
	rows, err := q(ctx).RunnerDemand(ctx, dp)
	if err != nil {
		return api.RunnerDemand{}, internalError(err)
	}
	sup, err := q(ctx).RunnerSupply(ctx, sp)
	if err != nil {
		return api.RunnerDemand{}, internalError(err)
	}
	out := api.RunnerDemand{Class: class, Labels: names, Sets: []api.RunnerDemandSet{},
		Runners: api.RunnerSupply{Active: sup.Busy, Idle: sup.Idle, Offline: sup.Offline, Unstarted: sup.Unstarted}}
	if self != nil {
		out.ScaleSet = *self
	}
	if out.Labels == nil {
		out.Labels = []string{}
	}
	for _, r := range rows {
		set := api.RunnerDemandSet{RunsOn: r.RunsOn, Queued: r.Queued, Held: r.Held, Running: r.Running, Ceded: r.Ceded}
		if r.Queued > 0 {
			set.OldestQueuedAt = r.OldestQueuedAt
			if out.OldestQueuedAt.IsZero() || r.OldestQueuedAt.Before(out.OldestQueuedAt) {
				out.OldestQueuedAt = r.OldestQueuedAt
			}
		}
		out.Queued += r.Queued
		out.Held += r.Held
		out.Running += r.Running
		out.Ceded += r.Ceded
		out.Sets = append(out.Sets, set)
	}
	return out, nil
}

func (s *Server) createJitRunner(ctx context.Context, l layer, body *api.CreateJitRunner) (api.JitRunner, error) {
	if body == nil {
		return api.JitRunner{}, invalid("name", "required")
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 255 {
		return api.JitRunner{}, invalid("name", "1 to 255 characters")
	}
	class := body.Class
	if class == "" {
		class = api.RunnerStandard
	}
	if !class.Valid() {
		return api.JitRunner{}, invalid("class", "standard or agent")
	}
	names := demandLabels(body.Labels)
	if len(names) == 0 || len(body.Labels) > 64 {
		return api.JitRunner{}, invalid("labels", "1 to 64 labels")
	}
	for _, n := range names {
		if len(n) > 255 {
			return api.JitRunner{}, invalid("labels", "a label's name is at most 255 characters")
		}
	}
	within := jitStartWithin
	if body.StartWithin != 0 {
		within = time.Duration(body.StartWithin) * time.Second
	}
	if within < time.Minute || within > jitStartWithinMax {
		return api.JitRunner{}, invalid("start_within", "from 60 seconds to a day")
	}
	tok, hash := actions.NewRunnerToken()
	now := s.now()
	startBy := now.Add(within)
	p := db.CreateJitRunnerParams{Class: string(class), Name: name, Labels: names, TokenHash: hash, Now: now, StartBy: startBy}
	if l.rid != nil {
		p.Repo = l.rid
	} else {
		p.Org = l.oid
	}
	r, err := q(ctx).CreateJitRunner(ctx, p)
	switch {
	case store.IsCode(err, "42501"):
		return api.JitRunner{}, notFound()
	case store.IsCode(err, "54000"):
		return api.JitRunner{}, problem(http.StatusConflict, "too_many_runners",
			"The scope has 1000 just-in-time runners that haven't started; remove some first.")
	case err != nil:
		return api.JitRunner{}, internalError(err)
	}
	url := strings.TrimSuffix(s.baseURL, "/")
	st := stateFrom(ctx)
	st.resource = "runner:" + strconv.FormatInt(r.ID, 10)
	st.detail = map[string]any{"runner_id": r.ID, "name": name, "class": class, "labels": names, "scope": l.level, "start_by": startBy}
	scope := api.RunnerScopeOrg
	if l.rid != nil {
		scope = api.RunnerScopeRepo
	}
	return api.JitRunner{
		Runner: api.Runner{Id: r.ID, Name: name, Class: class, Labels: names, Ephemeral: true, Jit: true, CreatedAt: now,
			Scope: scope, Status: api.RunnerOffline},
		Uuid: r.Uuid, Token: tok, Url: url, Labels: body.Labels, StartBy: startBy,
		EncodedJitConfig: actions.JitConfig(r.ID, r.Uuid.String(), name, tok, url, body.Labels),
	}, nil
}

func (s *Server) GetOrgRunnerDemand(ctx context.Context, req api.GetOrgRunnerDemandRequestObject) (api.GetOrgRunnerDemandResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	d, err := s.runnerDemand(ctx, l, req.Params.Class, req.Params.Label, req.Params.ScaleSet)
	if err != nil {
		return nil, err
	}
	return api.GetOrgRunnerDemand200JSONResponse(d), nil
}

func (s *Server) GetRepoRunnerDemand(ctx context.Context, req api.GetRepoRunnerDemandRequestObject) (api.GetRepoRunnerDemandResponseObject, error) {
	d, err := s.runnerDemand(ctx, s.repoLayer(ctx), req.Params.Class, req.Params.Label, req.Params.ScaleSet)
	if err != nil {
		return nil, err
	}
	return api.GetRepoRunnerDemand200JSONResponse(d), nil
}

func (s *Server) CreateOrgJitRunner(ctx context.Context, req api.CreateOrgJitRunnerRequestObject) (api.CreateOrgJitRunnerResponseObject, error) {
	l, err := s.runnerAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	r, err := s.createJitRunner(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgJitRunner201JSONResponse(r), nil
}

func (s *Server) CreateRepoJitRunner(ctx context.Context, req api.CreateRepoJitRunnerRequestObject) (api.CreateRepoJitRunnerResponseObject, error) {
	r, err := s.createJitRunner(ctx, s.repoLayer(ctx), req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateRepoJitRunner201JSONResponse(r), nil
}
