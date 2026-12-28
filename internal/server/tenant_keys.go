package server

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/kms"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// An enterprise's own key (docs/design/customer-kms.md): its owners set,
// rotate and remove it here; while it is unavailable the enterprise's
// requests are refused (tenantLocked).

// tenantKeyOps answer while the enterprise's key is unavailable, so its
// owners can see why and put it right.
var tenantKeyOps = map[string]bool{"GetTenantKey": true, "SetTenantKey": true, "DeleteTenantKey": true, "RotateTenantKey": true}

func tenantKeyUnavailable() *Problem {
	return problem(http.StatusServiceUnavailable, "tenant_key_unavailable",
		"This enterprise's own encryption key is unavailable: its data can't be read until an owner restores Hagane's access to the key.")
}

// tenantLocked says whether enterprise eid's key is unavailable. A keyring
// that can't tell is taken as locked: the request would fail on the first
// secret it met anyway.
func (s *Server) tenantLocked(ctx context.Context, eid string) bool {
	if s.keys == nil || eid == "" {
		return false
	}
	id, err := uuid.Parse(eid)
	if err != nil {
		return false
	}
	locked, err := s.keys.Unavailable(ctx, id)
	if err != nil {
		slog.ErrorContext(ctx, "kms: is the enterprise's key available", "enterprise", eid, "err", err)
		return true
	}
	return locked
}

// tenantHasKey says whether enterprise eid has a key of its own; one the
// keyring can't tell about is taken as having one.
func (s *Server) tenantHasKey(ctx context.Context, eid string) bool {
	if s.keys == nil {
		return false
	}
	id, err := uuid.Parse(eid)
	if err != nil {
		return false
	}
	has, err := s.keys.HasKey(ctx, id)
	return has || err != nil
}

// tenantKeyOut is the caller's enterprise's key as the API shows it.
func tenantKeyOut(ctx context.Context) (api.TenantKey, error) {
	rows, err := q(ctx).TenantKey(ctx)
	if err != nil {
		return api.TenantKey{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.TenantKey{}, notFound()
	}
	r := rows[0]
	if !r.Found {
		return api.TenantKey{Provider: api.TenantKeyProviderNone, State: api.TenantKeyState("available"), StateReason: api.TenantKeyStateReasonEmpty}, nil
	}
	c, err := kms.ParseConfig(r.Provider, r.Key, r.Options)
	if err != nil {
		return api.TenantKey{}, internalError(err)
	}
	out := api.TenantKey{Provider: api.TenantKeyProvider(r.Provider), Key: r.Key, RoleArn: c.RoleARN, ExternalId: c.ExternalID,
		Region: c.Region, ServiceAccount: c.ServiceAccount, TenantId: c.TenantID, ClientId: c.ClientID,
		State: api.TenantKeyState(r.State), StateReason: api.TenantKeyStateReason(r.StateReason), StateChangedAt: r.StateChangedAt,
		LastError: r.LastError, Deks: int(r.Deks), RetiredDeks: int(r.Retired), CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt}
	if !r.LastCheckedAt.Equal(epoch) {
		out.LastCheckedAt = r.LastCheckedAt
	}
	return out, nil
}

// putTenantKey puts the caller's enterprise's DEKs under to (newDEKs: new
// ones, the old retired), in the request's transaction.
func (s *Server) putTenantKey(ctx context.Context, cur db.TenantKeyRow, to kms.Config, newDEKs bool) (api.TenantKey, error) {
	if s.keys == nil {
		return api.TenantKey{}, problem(http.StatusServiceUnavailable, "no_keyring", "This server doesn't keep enterprises' own keys.")
	}
	p := principalFrom(ctx)
	eid, err := uuid.Parse(p.Enterprise)
	if err != nil {
		return api.TenantKey{}, notFound()
	}
	var from *kms.Config
	if cur.Found {
		c, err := kms.ParseConfig(cur.Provider, cur.Key, cur.Options)
		if err != nil {
			return api.TenantKey{}, internalError(err)
		}
		from = &c
	}
	deks, err := q(ctx).TenantKeyDEKs(ctx)
	if err != nil {
		return api.TenantKey{}, internalError(err)
	}
	plan, err := s.keys.Plan(ctx, eid, from, to, deks, newDEKs)
	switch {
	case errors.Is(err, kms.ErrCurrentKey):
		return api.TenantKey{}, problem(http.StatusUnprocessableEntity, "current_key_refused",
			"The enterprise's current key didn't give back its keys, so they can't be moved: "+err.Error())
	case errors.Is(err, kms.ErrNewKey):
		return api.TenantKey{}, problem(http.StatusUnprocessableEntity, "key_refused",
			"Hagane couldn't encrypt and decrypt with the key: "+err.Error())
	case err != nil:
		return api.TenantKey{}, internalError(err)
	}
	switch res, err := q(ctx).TenantKeyPut(ctx, db.TenantKeyPutParams{Provider: to.Provider, Key: to.Key, Options: to.Options(),
		Generation: cur.Generation, Deks: kms.PlanJSON(plan), At: s.now()}); {
	case err != nil:
		return api.TenantKey{}, internalError(err)
	case res == "forbidden":
		return api.TenantKey{}, notFound()
	case res == "changed":
		return api.TenantKey{}, problem(http.StatusConflict, "changed", "The enterprise's keys changed meanwhile. Try again.")
	case res != "":
		return api.TenantKey{}, internalError(errors.New(res))
	}
	// Every process drops what it kept when the transaction commits
	// (NOTIFY hagane_auth); this one at once too.
	s.keys.Drop(eid)
	out, err := tenantKeyOut(ctx)
	if err != nil {
		return api.TenantKey{}, err
	}
	st := stateFrom(ctx)
	st.resource = "tenant_key"
	detail := map[string]any{"provider": to.Provider, "key": to.Key, "deks": len(plan)}
	if from != nil {
		detail["was_provider"], detail["was_key"] = from.Provider, from.Key
	}
	if newDEKs {
		detail["new_deks"] = true
	}
	st.detail = detail
	return out, nil
}

// currentTenantKey is the caller's enterprise's key row.
func currentTenantKey(ctx context.Context) (db.TenantKeyRow, error) {
	rows, err := q(ctx).TenantKey(ctx)
	if err != nil {
		return db.TenantKeyRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.TenantKeyRow{}, notFound()
	}
	return rows[0], nil
}

func (s *Server) GetTenantKey(ctx context.Context, _ api.GetTenantKeyRequestObject) (api.GetTenantKeyResponseObject, error) {
	out, err := tenantKeyOut(ctx)
	if err != nil {
		return nil, err
	}
	return api.GetTenantKey200JSONResponse(out), nil
}

func (s *Server) SetTenantKey(ctx context.Context, req api.SetTenantKeyRequestObject) (api.SetTenantKeyResponseObject, error) {
	b := req.Body
	to := kms.Config{Provider: string(b.Provider), Key: strings.TrimSpace(b.Key), RoleARN: strings.TrimSpace(b.RoleArn),
		ExternalID: b.ExternalId, Region: strings.TrimSpace(b.Region), ServiceAccount: strings.TrimSpace(b.ServiceAccount),
		TenantID: strings.TrimSpace(b.TenantId), ClientID: strings.TrimSpace(b.ClientId)}
	if err := to.Check(); err != nil {
		return nil, invalid("key", strings.TrimPrefix(err.Error(), "kms: "))
	}
	cur, err := currentTenantKey(ctx)
	if err != nil {
		return nil, err
	}
	out, err := s.putTenantKey(ctx, cur, to, false)
	if err != nil {
		return nil, err
	}
	return api.SetTenantKey200JSONResponse(out), nil
}

func (s *Server) RotateTenantKey(ctx context.Context, req api.RotateTenantKeyRequestObject) (api.RotateTenantKeyResponseObject, error) {
	cur, err := currentTenantKey(ctx)
	if err != nil {
		return nil, err
	}
	if !cur.Found {
		return nil, problem(http.StatusNotFound, "no_tenant_key", "The enterprise has no key of its own to rotate.")
	}
	to, err := kms.ParseConfig(cur.Provider, cur.Key, cur.Options)
	if err != nil {
		return nil, internalError(err)
	}
	out, err := s.putTenantKey(ctx, cur, to, req.Body != nil && req.Body.Deks)
	if err != nil {
		return nil, err
	}
	return api.RotateTenantKey200JSONResponse(out), nil
}

func (s *Server) DeleteTenantKey(ctx context.Context, _ api.DeleteTenantKeyRequestObject) (api.DeleteTenantKeyResponseObject, error) {
	cur, err := currentTenantKey(ctx)
	if err != nil {
		return nil, err
	}
	if !cur.Found || cur.Provider == kms.Instance {
		return nil, problem(http.StatusNotFound, "no_tenant_key", "The enterprise has no key of its own to remove.")
	}
	out, err := s.putTenantKey(ctx, cur, kms.Config{Provider: kms.Instance}, false)
	if err != nil {
		return nil, err
	}
	return api.DeleteTenantKey200JSONResponse(out), nil
}

// scoped is ctx sealing for the enterprise of the caller, when there is
// one and nothing narrower was set.
func scoped(ctx context.Context, p *Principal) context.Context {
	if _, ok := secrets.ScopeFrom(ctx); ok || p == nil {
		return ctx
	}
	if id, err := uuid.Parse(p.Enterprise); err == nil {
		return secrets.ForEnterprise(ctx, id)
	}
	return ctx
}
