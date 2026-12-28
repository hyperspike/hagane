package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/orgstorage"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Org storage quotas (docs/design/org-quotas-and-health.md, part 1).

// GitSizes is a Git that can say how many bytes repos' git data takes, by
// gitdb's id. gitdb has no RPC for it yet, so only the fake is one; the
// reconcile leaves git's bytes alone without it.
type GitSizes interface {
	RepoSizes(ctx context.Context, gitdbIDs []int64) (map[int64]int64, error)
}

const (
	// storageReconcileEvery is how long an org's counters go before they
	// are checked against its rows, and storageReconcileBatch how many
	// orgs one pass checks.
	storageReconcileEvery = time.Hour
	storageReconcileBatch = 50
)

// storageFull is the refusal of an upload of size bytes (0: unknown) into
// an org that uses used of its quota, or nil when it fits.
func storageFull(used, quota, size int64) error {
	if orgstorage.Refuses(used, quota, size) {
		return problem(http.StatusConflict, "quota", orgstorage.Message(used, quota))
	}
	return nil
}

// repoStorageFull refuses an upload of size bytes into repo when its org's
// storage is full.
func (s *Server) repoStorageFull(ctx context.Context, repo uuid.UUID, size int64) error {
	st, err := q(ctx).RepoOrgStorageState(ctx, db.RepoOrgStorageStateParams{InstanceQuota: s.orgStorageQuota, Repo: repo})
	if store.NotFound(err) {
		return nil
	}
	if err != nil {
		return internalError(err)
	}
	return storageFull(st.Used, st.Quota, size)
}

// orgStorageFull is repoStorageFull for an org.
func (s *Server) orgStorageFull(ctx context.Context, org uuid.UUID, size int64) error {
	st, err := q(ctx).OrgStorageState(ctx, db.OrgStorageStateParams{Org: org, InstanceQuota: s.orgStorageQuota})
	if store.NotFound(err) {
		return nil
	}
	if err != nil {
		return internalError(err)
	}
	return storageFull(st.Used, st.Quota, size)
}

// OrgStorageFull is for Actions (actions.Options.StorageFull): the message
// refusing an upload of size bytes into org, or "" when it fits.
func (s *Server) OrgStorageFull(ctx context.Context, org uuid.UUID, size int64) (string, error) {
	st, err := s.store.Queries().OrgStorageState(ctx, db.OrgStorageStateParams{Org: org, InstanceQuota: s.orgStorageQuota})
	if store.NotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if orgstorage.Refuses(st.Used, st.Quota, size) {
		return orgstorage.Message(st.Used, st.Quota), nil
	}
	return "", nil
}

// storageLevel is ok, warning or full, as the job judges it.
func storageLevel(used, quota int64, warn int32) string {
	switch {
	case quota <= 0:
		return "ok"
	case used >= quota:
		return "full"
	case used*100 >= quota*int64(warn):
		return "warning"
	}
	return "ok"
}

func warnAt(quota int64, warn int32) int64 {
	if quota <= 0 {
		return 0
	}
	return quota * int64(warn) / 100
}

func storageCategories[T any](rows []T, f func(T) (string, int64)) []api.StorageCategory {
	out := make([]api.StorageCategory, 0, len(rows))
	for _, r := range rows {
		c, b := f(r)
		out = append(out, api.StorageCategory{Category: api.StorageCategoryCategory(c), Bytes: b})
	}
	return out
}

// GetOrgStorage is the getOrgStorage operation.
func (s *Server) GetOrgStorage(ctx context.Context, req api.GetOrgStorageRequestObject) (api.GetOrgStorageResponseObject, error) {
	id, err := orgID(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	st, err := q(ctx).OrgStorageState(ctx, db.OrgStorageStateParams{Org: id, InstanceQuota: s.orgStorageQuota})
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	cats, err := q(ctx).OrgStorageUsage(ctx, id)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.OrgStorage{Used: st.Used, Quota: st.Quota, QuotaFrom: api.OrgStorageQuotaFrom(st.QuotaFrom),
		WarnAt: warnAt(st.Quota, st.WarnPercent), Level: api.OrgStorageLevel(storageLevel(st.Used, st.Quota, st.WarnPercent)),
		Categories: storageCategories(cats, func(r db.OrgStorageUsageRow) (string, int64) { return r.Category, r.Bytes })}
	if !st.ReconciledAt.Equal(time.Unix(0, 0)) {
		out.ReconciledAt = st.ReconciledAt
	}
	return api.GetOrgStorage200JSONResponse(out), nil
}

func (s *Server) enterpriseStorage(ctx context.Context, eid uuid.UUID) (api.EnterpriseStorage, error) {
	set, err := q(ctx).StorageSettings(ctx, eid)
	if err != nil {
		return api.EnterpriseStorage{}, internalError(err)
	}
	cats, err := q(ctx).HealthStorage(ctx, eid)
	if err != nil {
		return api.EnterpriseStorage{}, internalError(err)
	}
	out := api.EnterpriseStorage{WarnPercent: int(set.WarnPercent), InstanceQuota: s.orgStorageQuota,
		Categories: storageCategories(cats, func(r db.HealthStorageRow) (string, int64) { return r.Category, r.Bytes })}
	if set.DefaultQuota >= 0 {
		out.DefaultQuota = &set.DefaultQuota
	}
	return out, nil
}

// GetEnterpriseStorage is the getEnterpriseStorage operation.
func (s *Server) GetEnterpriseStorage(ctx context.Context, req api.GetEnterpriseStorageRequestObject) (api.GetEnterpriseStorageResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.enterpriseStorage(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseStorage200JSONResponse(out), nil
}

// SetEnterpriseStorage is the setEnterpriseStorage operation.
func (s *Server) SetEnterpriseStorage(ctx context.Context, req api.SetEnterpriseStorageRequestObject) (api.SetEnterpriseStorageResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if b.WarnPercent < 1 || b.WarnPercent > 99 {
		return nil, invalid("warn_percent", "a percentage from 1 to 99")
	}
	if b.DefaultQuota != nil && *b.DefaultQuota < 0 {
		return nil, invalid("default_quota", "bytes, 0 for no limit")
	}
	was, err := q(ctx).SetStorageSettings(ctx, db.SetStorageSettingsParams{Enterprise: eid, DefaultQuota: b.DefaultQuota,
		WarnPercent: int32(b.WarnPercent), Now: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = map[string]any{"default_quota": b.DefaultQuota, "warn_percent": b.WarnPercent,
		"was": map[string]any{"default_quota": nilIfNegative(was.WasQuota), "warn_percent": was.WasWarn}}
	out, err := s.enterpriseStorage(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.SetEnterpriseStorage200JSONResponse(out), nil
}

func nilIfNegative(n int64) *int64 {
	if n < 0 {
		return nil
	}
	return &n
}

func orgLimitOut(r db.EnterpriseStorageOrgsRow, warn int32) api.OrgStorageLimit {
	out := api.OrgStorageLimit{Org: r.Login, Used: r.Used, Quota: r.Quota, QuotaFrom: api.OrgStorageLimitQuotaFrom(r.QuotaFrom),
		Override: nilIfNegative(r.Override)}
	out.Level = api.OrgStorageLimitLevel(storageLevel(r.Used, r.Quota, warn))
	if !r.ReconciledAt.Equal(time.Unix(0, 0)) {
		out.ReconciledAt = r.ReconciledAt
	}
	return out
}

// ListEnterpriseStorageOrgs is the listEnterpriseStorageOrgs operation.
func (s *Server) ListEnterpriseStorageOrgs(ctx context.Context, req api.ListEnterpriseStorageOrgsRequestObject) (api.ListEnterpriseStorageOrgsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	lim := 30
	if req.Params.Limit != 0 {
		lim = min(max(req.Params.Limit, 1), 100)
	}
	set, err := q(ctx).StorageSettings(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	rows, err := q(ctx).EnterpriseStorageOrgs(ctx, db.EnterpriseStorageOrgsParams{Enterprise: eid, InstanceQuota: s.orgStorageQuota,
		After: req.Params.After, Lim: int32(lim)})
	if err != nil {
		return nil, internalError(err)
	}
	out := api.OrgStorageLimits{Orgs: make([]api.OrgStorageLimit, 0, len(rows))}
	for _, r := range rows {
		out.Orgs = append(out.Orgs, orgLimitOut(r, set.WarnPercent))
	}
	if len(rows) == lim {
		out.Next = rows[len(rows)-1].Login
	}
	return api.ListEnterpriseStorageOrgs200JSONResponse(out), nil
}

// setOrgQuota sets org's override (nil removes it) and returns its limit.
func (s *Server) setOrgQuota(ctx context.Context, slug, org string, quota *int64) (api.OrgStorageLimit, error) {
	eid, err := enterpriseID(ctx, slug)
	if err != nil {
		return api.OrgStorageLimit{}, err
	}
	res, err := q(ctx).SetOrgStorageQuota(ctx, db.SetOrgStorageQuotaParams{Enterprise: eid, Login: org, Quota: quota})
	if err != nil {
		return api.OrgStorageLimit{}, internalError(err)
	}
	if res.Problem == "no_org" {
		return api.OrgStorageLimit{}, problem(http.StatusNotFound, "not_found", "The enterprise has no org "+org+".")
	}
	st := stateFrom(ctx)
	st.resource = "org:" + res.Org.String()
	st.detail = map[string]any{"quota": quota, "was": nilIfNegative(res.Was)}
	set, err := q(ctx).StorageSettings(ctx, eid)
	if err != nil {
		return api.OrgStorageLimit{}, internalError(err)
	}
	now, err := q(ctx).OrgStorageState(ctx, db.OrgStorageStateParams{Org: res.Org, InstanceQuota: s.orgStorageQuota})
	if err != nil {
		return api.OrgStorageLimit{}, internalError(err)
	}
	override := int64(-1)
	if quota != nil {
		override = *quota
	}
	return orgLimitOut(db.EnterpriseStorageOrgsRow{OrgID: res.Org, Login: org, Used: now.Used, Quota: now.Quota, QuotaFrom: now.QuotaFrom,
		Override: override, Level: now.Level, ReconciledAt: now.ReconciledAt}, set.WarnPercent), nil
}

// SetOrgStorageQuota is the setOrgStorageQuota operation.
func (s *Server) SetOrgStorageQuota(ctx context.Context, req api.SetOrgStorageQuotaRequestObject) (api.SetOrgStorageQuotaResponseObject, error) {
	if req.Body.Quota < 0 {
		return nil, invalid("quota", "bytes, 0 for no limit")
	}
	quota := req.Body.Quota
	out, err := s.setOrgQuota(ctx, req.Enterprise, req.Org, &quota)
	if err != nil {
		return nil, err
	}
	return api.SetOrgStorageQuota200JSONResponse(out), nil
}

// DeleteOrgStorageQuota is the deleteOrgStorageQuota operation.
func (s *Server) DeleteOrgStorageQuota(ctx context.Context, req api.DeleteOrgStorageQuotaRequestObject) (api.DeleteOrgStorageQuotaResponseObject, error) {
	out, err := s.setOrgQuota(ctx, req.Enterprise, req.Org, nil)
	if err != nil {
		return nil, err
	}
	return api.DeleteOrgStorageQuota200JSONResponse(out), nil
}

// RunStorage keeps the orgs' storage counters: every pass, on one replica
// at a time (the leader), it reconciles the orgs checked longest ago and
// sets every org's level, telling owners when it rises.
func (s *Server) RunStorage(ctx context.Context, every time.Duration) {
	for {
		err := metrics.Run(ctx, "storage", func(ctx context.Context) error {
			_, err := s.leader(ctx, "storage", s.StorageOnce)
			return err
		})
		if err != nil && ctx.Err() == nil {
			slog.Warn("storage", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

// StorageOnce is one pass of RunStorage, whoever else runs one.
func (s *Server) StorageOnce(ctx context.Context) error {
	qs := s.store.Queries()
	now := s.now()
	due, err := qs.OrgStorageDue(ctx, db.OrgStorageDueParams{Before: now.Add(-storageReconcileEvery), Lim: storageReconcileBatch})
	if err != nil {
		return err
	}
	sizes, _ := s.git.(GitSizes)
	var errs []error
	for _, o := range due {
		var git *int64
		if sizes != nil {
			n, err := s.gitBytes(ctx, sizes, o.GitdbIds)
			if err != nil {
				errs = append(errs, err) // git keeps its last figure
			} else {
				git = &n
			}
		}
		drift, err := qs.OrgStorageReconcile(ctx, db.OrgStorageReconcileParams{Org: o.OrgID, Git: git, Now: now})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if drift != 0 {
			slog.Debug("storage: reconciled", "org", o.OrgID, "drift", drift)
		}
	}
	if _, err := qs.OrgStorageLevels(ctx, db.OrgStorageLevelsParams{InstanceQuota: s.orgStorageQuota, Now: now}); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s *Server) gitBytes(ctx context.Context, g GitSizes, ids []int64) (int64, error) {
	if len(ids) == 0 {
		return 0, nil
	}
	m, err := g.RepoSizes(ctx, ids)
	if err != nil {
		return 0, err
	}
	var n int64
	for _, id := range ids {
		n += m[id]
	}
	return n, nil
}
