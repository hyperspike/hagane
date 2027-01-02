package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Webhooks (00038): the event outbox's consumer, internal/webhook. A hook
// belongs to a repo (repo.webhooks.*, admins) or an org (org.webhooks.*,
// owners: every repo's events). The authorize middleware has checked the
// permission; RLS checks it again. The secret is sealed, bound to the
// hook's id, and shown only when it is made.

// hookAt is where a hook lives: a repo or an org (a rulesets layer).
func (s *Server) hookAt(ctx context.Context, org string) (layer, error) {
	if org == "" {
		return s.repoLayer(ctx), nil
	}
	return orgLayer(ctx, org)
}

func (l layer) hookKey() (repo, org *uuid.UUID) {
	if l.rid != nil {
		return l.rid, nil
	}
	return nil, l.oid
}

func webhookAPI(ctx context.Context, h db.Webhook) (api.Webhook, error) {
	out := api.Webhook{Id: h.ID, Url: h.Url, Events: h.Events, Active: h.Active, Format: api.WebhookFormat(h.Format), Confidential: h.Confidential, CreatedAt: h.CreatedAt, UpdatedAt: h.UpdatedAt}
	if h.CreatedBy != nil {
		rs, err := refs(ctx, []uuid.UUID{*h.CreatedBy})
		if err != nil {
			return api.Webhook{}, err
		}
		out.CreatedBy = rs[*h.CreatedBy]
	}
	return out, nil
}

// confidentialHook refuses a change to a hook that sends confidential
// issues, or making one, by a caller who may not read them: it could send
// them anywhere. An org's hooks are its owners', who may on its repos;
// which each repo's events go to one is checked as they are sent.
func confidentialHook(ctx context.Context, l layer) error {
	ok := l.rid != nil && slices.Contains(viewerPermissions(ctx), confidentialRead)
	if l.rid == nil {
		p, c := principalFrom(ctx), credentialFrom(ctx)
		if c == nil || c.Perms == nil {
			ok = p != nil && p.Kind != "agent"
		} else {
			ok = slices.Contains(c.Perms, confidentialRead)
		}
	}
	if !ok {
		return problem(http.StatusForbidden, "forbidden", "A webhook that sends confidential issues needs "+confidentialRead+" to set up or change.")
	}
	return nil
}

func hookURL(u string) error {
	p, err := url.Parse(u)
	if err != nil || p.Scheme != "https" || p.Hostname() == "" || p.User != nil || p.Fragment != "" {
		return problem(http.StatusBadRequest, "invalid_url", "The URL must be https://, with a host and no user or fragment.")
	}
	return nil
}

// hookEvents is the patterns, deduplicated and sorted.
func hookEvents(ev []string) []string {
	out := slices.Clone(ev)
	slices.Sort(out)
	return slices.Compact(out)
}

// newHookSecret is a Standard Webhooks secret: whsec_ and 24 random bytes.
func newHookSecret() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return "whsec_" + base64.StdEncoding.EncodeToString(b)
}

func (s *Server) getHook(ctx context.Context, l layer, id uuid.UUID) (db.Webhook, error) {
	rk, ok := l.hookKey()
	h, err := q(ctx).GetWebhook(ctx, db.GetWebhookParams{ID: id, RepoID: rk, OrgID: ok})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Webhook{}, notFound()
	}
	if err != nil {
		return db.Webhook{}, internalError(err)
	}
	return h, nil
}

func hookAudited(ctx context.Context, l layer, id uuid.UUID, detail map[string]any) {
	st := stateFrom(ctx)
	st.resource = "webhook:" + id.String()
	detail[l.level] = l.source
	st.detail = detail
}

func (s *Server) listHooks(ctx context.Context, l layer, cursor api.CursorParam, lim api.LimitParam) (api.WebhookPage, error) {
	after, err := cursorOr(cursor)
	if err != nil {
		return api.WebhookPage{}, err
	}
	rk, ok := l.hookKey()
	arg := db.ListWebhooksParams{RepoID: rk, OrgID: ok}
	if after != "" {
		at, id, _ := strings.Cut(after, "\x00")
		t, terr := time.Parse(time.RFC3339Nano, at)
		u, uerr := uuid.Parse(id)
		if terr != nil || uerr != nil {
			return api.WebhookPage{}, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		arg.AfterAt, arg.AfterID = t, u
	}
	limit := limitOr(lim)
	arg.Lim = int32(limit + 1) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	rows, err := q(ctx).ListWebhooks(ctx, arg)
	if err != nil {
		return api.WebhookPage{}, internalError(err)
	}
	page := api.WebhookPage{Items: []api.Webhook{}}
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.NextCursor = encodeCursor(last.CreatedAt.Format(time.RFC3339Nano) + "\x00" + last.ID.String())
			break
		}
		h, err := webhookAPI(ctx, r)
		if err != nil {
			return api.WebhookPage{}, err
		}
		page.Items = append(page.Items, h)
	}
	return page, nil
}

func (s *Server) createHook(ctx context.Context, l layer, b *api.CreateWebhook) (api.Webhook, error) {
	if err := hookURL(b.Url); err != nil {
		return api.Webhook{}, err
	}
	if b.Confidential {
		if err := confidentialHook(ctx, l); err != nil {
			return api.Webhook{}, err
		}
	}
	secret := b.Secret
	if secret == "" {
		secret = newHookSecret()
	}
	id := uuid.New()
	sealed, err := s.sealSecret(ctx, "webhooks", "secret", id, secret)
	if err != nil {
		return api.Webhook{}, err
	}
	active := b.Active == nil || *b.Active
	events := hookEvents(b.Events)
	format := b.Format
	if format == "" {
		format = api.WebhookHagane
	}
	rk, ok := l.hookKey()
	var by *uuid.UUID
	if p := principalFrom(ctx); p != nil {
		by = uuidPtr(p.ID)
	}
	if _, err := q(ctx).CreateWebhook(ctx, db.CreateWebhookParams{ID: id, EnterpriseID: l.eid, OrgID: ok, RepoID: rk, Url: b.Url,
		Secret: sealed, Events: events, Active: active, Format: string(format), Confidential: b.Confidential, CreatedBy: by, At: s.now()}); err != nil {
		return api.Webhook{}, internalError(err)
	}
	hookAudited(ctx, l, id, map[string]any{"url": b.Url, "events": events, "active": active, "format": format, "confidential": b.Confidential})
	h, err := s.getHook(ctx, l, id)
	if err != nil {
		return api.Webhook{}, err
	}
	out, err := webhookAPI(ctx, h)
	out.Secret = secret
	return out, err
}

func (s *Server) updateHook(ctx context.Context, l layer, id uuid.UUID, b *api.UpdateWebhook) (api.Webhook, error) {
	if b.Url != nil {
		if err := hookURL(*b.Url); err != nil {
			return api.Webhook{}, err
		}
	}
	old, err := s.getHook(ctx, l, id)
	if err != nil {
		return api.Webhook{}, err
	}
	// Sending a hook's events somewhere new, or sending it confidential
	// ones, is as risky as making the hook (step-up-ssf-dbsc.md §1).
	if (b.Url != nil && *b.Url != old.Url) || (b.Confidential != nil && *b.Confidential && !old.Confidential) {
		if err := s.requireStepUp(ctx); err != nil {
			return api.Webhook{}, err
		}
	}
	if old.Confidential || (b.Confidential != nil && *b.Confidential) {
		if err := confidentialHook(ctx, l); err != nil {
			return api.Webhook{}, err
		}
	}
	rk, ok := l.hookKey()
	arg := db.UpdateWebhookParams{ID: id, RepoID: rk, OrgID: ok, Url: b.Url, Active: b.Active, Confidential: b.Confidential, At: s.now()}
	detail := map[string]any{}
	if b.Confidential != nil {
		detail["confidential"] = *b.Confidential
	}
	if b.Url != nil {
		detail["url"] = *b.Url
	}
	if b.Events != nil {
		arg.Events = hookEvents(*b.Events)
		detail["events"] = arg.Events
	}
	if b.Active != nil {
		detail["active"] = *b.Active
	}
	if b.Format != nil {
		f := string(*b.Format)
		arg.Format, detail["format"] = &f, f
	}
	secret := ""
	if b.RotateSecret != nil && *b.RotateSecret {
		secret = newHookSecret()
		sealed, err := s.sealSecret(ctx, "webhooks", "secret", id, secret)
		if err != nil {
			return api.Webhook{}, err
		}
		arg.Secret = &sealed
		detail["rotated_secret"] = true
	}
	n, err := q(ctx).UpdateWebhook(ctx, arg)
	if err != nil {
		return api.Webhook{}, internalError(err)
	}
	if n == 0 {
		return api.Webhook{}, notFound()
	}
	hookAudited(ctx, l, id, detail)
	h, err := s.getHook(ctx, l, id)
	if err != nil {
		return api.Webhook{}, err
	}
	out, err := webhookAPI(ctx, h)
	out.Secret = secret
	return out, err
}

func (s *Server) deleteHook(ctx context.Context, l layer, id uuid.UUID) error {
	h, err := s.getHook(ctx, l, id)
	if err != nil {
		return err
	}
	rk, ok := l.hookKey()
	n, err := q(ctx).DeleteWebhook(ctx, db.DeleteWebhookParams{ID: id, RepoID: rk, OrgID: ok})
	if err != nil {
		return internalError(err)
	}
	if n == 0 {
		return notFound()
	}
	hookAudited(ctx, l, id, map[string]any{"url": h.Url})
	return nil
}

func deliveryAPI(d db.WebhookDelivery) api.WebhookDelivery {
	out := api.WebhookDelivery{Id: d.ID, EventId: d.EventID, EventSeq: d.EventSeq, EventType: d.EventType,
		State: api.WebhookDeliveryState(d.State), Attempts: int(d.Attempts), LastError: d.LastError, CreatedAt: d.CreatedAt}
	if d.State == "pending" {
		out.NextAttemptAt = d.NextAttemptAt
	}
	if d.LastStatus != nil {
		out.LastStatus = int(*d.LastStatus)
	}
	if d.DurationMs != nil {
		out.DurationMs = int(*d.DurationMs)
	}
	if d.DeliveredAt != nil {
		out.DeliveredAt = *d.DeliveredAt
	}
	return out
}

func (s *Server) listDeliveries(ctx context.Context, l layer, id uuid.UUID, cursor api.CursorParam, lim api.LimitParam) (api.WebhookDeliveryPage, error) {
	if _, err := s.getHook(ctx, l, id); err != nil {
		return api.WebhookDeliveryPage{}, err
	}
	before, err := cursorOr(cursor)
	if err != nil {
		return api.WebhookDeliveryPage{}, err
	}
	arg := db.ListWebhookDeliveriesParams{WebhookID: id, BeforeSeq: math.MaxInt64}
	if before != "" {
		n, err := strconv.ParseInt(before, 10, 64)
		if err != nil {
			return api.WebhookDeliveryPage{}, problem(http.StatusBadRequest, "invalid_cursor", "The cursor is not one this API issued.")
		}
		arg.BeforeSeq = n
	}
	limit := limitOr(lim)
	arg.Lim = int32(limit + 1) // #nosec G115 -- limit is at most 100, the limit parameter's maximum
	rows, err := q(ctx).ListWebhookDeliveries(ctx, arg)
	if err != nil {
		return api.WebhookDeliveryPage{}, internalError(err)
	}
	page := api.WebhookDeliveryPage{Items: []api.WebhookDelivery{}}
	for i, r := range rows {
		if i == limit {
			last := rows[limit-1]
			page.NextCursor = encodeCursor(strconv.FormatInt(last.EventSeq, 10))
			break
		}
		page.Items = append(page.Items, deliveryAPI(r))
	}
	return page, nil
}

func (s *Server) redeliver(ctx context.Context, l layer, id, did uuid.UUID) (api.WebhookDelivery, error) {
	if _, err := s.getHook(ctx, l, id); err != nil {
		return api.WebhookDelivery{}, err
	}
	d, err := q(ctx).RedeliverWebhookDelivery(ctx, db.RedeliverWebhookDeliveryParams{ID: did, WebhookID: id, At: s.now()})
	if errors.Is(err, pgx.ErrNoRows) {
		return api.WebhookDelivery{}, notFound()
	}
	if err != nil {
		return api.WebhookDelivery{}, internalError(err)
	}
	hookAudited(ctx, l, id, map[string]any{"delivery": did, "event_id": d.EventID, "event_type": d.EventType})
	return deliveryAPI(d), nil
}

// --- repo hooks ---

func (s *Server) ListRepoWebhooks(ctx context.Context, req api.ListRepoWebhooksRequestObject) (api.ListRepoWebhooksResponseObject, error) {
	p, err := s.listHooks(ctx, s.repoLayer(ctx), req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListRepoWebhooks200JSONResponse(p), nil
}

func (s *Server) CreateRepoWebhook(ctx context.Context, req api.CreateRepoWebhookRequestObject) (api.CreateRepoWebhookResponseObject, error) {
	h, err := s.createHook(ctx, s.repoLayer(ctx), req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateRepoWebhook201JSONResponse(h), nil
}

func (s *Server) GetRepoWebhook(ctx context.Context, req api.GetRepoWebhookRequestObject) (api.GetRepoWebhookResponseObject, error) {
	h, err := s.getHook(ctx, s.repoLayer(ctx), req.HookId)
	if err != nil {
		return nil, err
	}
	out, err := webhookAPI(ctx, h)
	if err != nil {
		return nil, err
	}
	return api.GetRepoWebhook200JSONResponse(out), nil
}

func (s *Server) UpdateRepoWebhook(ctx context.Context, req api.UpdateRepoWebhookRequestObject) (api.UpdateRepoWebhookResponseObject, error) {
	h, err := s.updateHook(ctx, s.repoLayer(ctx), req.HookId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateRepoWebhook200JSONResponse(h), nil
}

func (s *Server) DeleteRepoWebhook(ctx context.Context, req api.DeleteRepoWebhookRequestObject) (api.DeleteRepoWebhookResponseObject, error) {
	if err := s.deleteHook(ctx, s.repoLayer(ctx), req.HookId); err != nil {
		return nil, err
	}
	return api.DeleteRepoWebhook204Response{}, nil
}

func (s *Server) ListRepoWebhookDeliveries(ctx context.Context, req api.ListRepoWebhookDeliveriesRequestObject) (api.ListRepoWebhookDeliveriesResponseObject, error) {
	p, err := s.listDeliveries(ctx, s.repoLayer(ctx), req.HookId, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListRepoWebhookDeliveries200JSONResponse(p), nil
}

func (s *Server) RedeliverRepoWebhookDelivery(ctx context.Context, req api.RedeliverRepoWebhookDeliveryRequestObject) (api.RedeliverRepoWebhookDeliveryResponseObject, error) {
	d, err := s.redeliver(ctx, s.repoLayer(ctx), req.HookId, req.DeliveryId)
	if err != nil {
		return nil, err
	}
	return api.RedeliverRepoWebhookDelivery200JSONResponse(d), nil
}

// --- org hooks ---

func (s *Server) ListOrgWebhooks(ctx context.Context, req api.ListOrgWebhooksRequestObject) (api.ListOrgWebhooksResponseObject, error) {
	l, err := s.hookAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := s.listHooks(ctx, l, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgWebhooks200JSONResponse(p), nil
}

func (s *Server) CreateOrgWebhook(ctx context.Context, req api.CreateOrgWebhookRequestObject) (api.CreateOrgWebhookResponseObject, error) {
	l, err := s.hookAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	h, err := s.createHook(ctx, l, req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateOrgWebhook201JSONResponse(h), nil
}

func (s *Server) GetOrgWebhook(ctx context.Context, req api.GetOrgWebhookRequestObject) (api.GetOrgWebhookResponseObject, error) {
	l, err := s.hookAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	h, err := s.getHook(ctx, l, req.HookId)
	if err != nil {
		return nil, err
	}
	out, err := webhookAPI(ctx, h)
	if err != nil {
		return nil, err
	}
	return api.GetOrgWebhook200JSONResponse(out), nil
}

func (s *Server) UpdateOrgWebhook(ctx context.Context, req api.UpdateOrgWebhookRequestObject) (api.UpdateOrgWebhookResponseObject, error) {
	l, err := s.hookAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	h, err := s.updateHook(ctx, l, req.HookId, req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateOrgWebhook200JSONResponse(h), nil
}

func (s *Server) DeleteOrgWebhook(ctx context.Context, req api.DeleteOrgWebhookRequestObject) (api.DeleteOrgWebhookResponseObject, error) {
	l, err := s.hookAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	if err := s.deleteHook(ctx, l, req.HookId); err != nil {
		return nil, err
	}
	return api.DeleteOrgWebhook204Response{}, nil
}

func (s *Server) ListOrgWebhookDeliveries(ctx context.Context, req api.ListOrgWebhookDeliveriesRequestObject) (api.ListOrgWebhookDeliveriesResponseObject, error) {
	l, err := s.hookAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	p, err := s.listDeliveries(ctx, l, req.HookId, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListOrgWebhookDeliveries200JSONResponse(p), nil
}

func (s *Server) RedeliverOrgWebhookDelivery(ctx context.Context, req api.RedeliverOrgWebhookDeliveryRequestObject) (api.RedeliverOrgWebhookDeliveryResponseObject, error) {
	l, err := s.hookAt(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	d, err := s.redeliver(ctx, l, req.HookId, req.DeliveryId)
	if err != nil {
		return nil, err
	}
	return api.RedeliverOrgWebhookDelivery200JSONResponse(d), nil
}
