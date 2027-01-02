package server

// Chat, CH6 (00186, docs/design/chat.md, Retention, legal hold and
// export): how long an org keeps its channels' and threads' messages, how
// long an enterprise keeps its direct conversations', and the worker that
// deletes what has expired. Keeping for ever is the default; a legal hold
// on the enterprise, the org, the repo or anyone who wrote in a
// conversation keeps all of it (hagane_chat_conversation_held). A user's
// purge takes their messages with it, unless a hold keeps them (00186's
// hagane_purge_principal).

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// chatExpiryBatch is how many messages one statement deletes.
const chatExpiryBatch = 500

func int32p(p *int) *int32 {
	if p == nil {
		return nil
	}
	v := int32(*p) // #nosec G115 -- every caller checks the days first (retentionDays, evidenceDays), at most 36500
	return &v
}

func intp(p *int32) *int {
	if p == nil {
		return nil
	}
	v := int(*p)
	return &v
}

func retentionDays(field string, d *int) error {
	if d != nil && (*d < 1 || *d > 3650) {
		return invalid(field, "Keep for 1 to 3650 days, or null for ever.")
	}
	return nil
}

func (s *Server) GetOrganizationChatRetention(ctx context.Context, req api.GetOrganizationChatRetentionRequestObject) (api.GetOrganizationChatRetentionResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	r, err := q(ctx).OrgChatRetention(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetOrganizationChatRetention200JSONResponse{ChannelDays: intp(r.ChatRetentionChannelDays), ThreadDays: intp(r.ChatRetentionThreadDays)}, nil
}

func (s *Server) UpdateOrganizationChatRetention(ctx context.Context, req api.UpdateOrganizationChatRetentionRequestObject) (api.UpdateOrganizationChatRetentionResponseObject, error) {
	b := req.Body
	if err := retentionDays("channel_days", b.ChannelDays); err != nil {
		return nil, err
	}
	if err := retentionDays("thread_days", b.ThreadDays); err != nil {
		return nil, err
	}
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	was, err := q(ctx).SetOrgChatRetention(ctx, db.SetOrgChatRetentionParams{OrgID: a.OrgID, ChannelDays: int32p(b.ChannelDays), ThreadDays: int32p(b.ThreadDays)})
	if err != nil {
		if store.IsCode(err, "42501") {
			return nil, problem(http.StatusForbidden, "forbidden", "Only the org's owners set its chat retention.")
		}
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + req.Org
	st.detail = map[string]any{"org": req.Org, "channel_days": b.ChannelDays, "thread_days": b.ThreadDays,
		"channel_was": intp(was.ChannelWas), "thread_was": intp(was.ThreadWas)}
	return api.UpdateOrganizationChatRetention200JSONResponse(*b), nil
}

func (s *Server) GetEnterpriseChatRetention(ctx context.Context, req api.GetEnterpriseChatRetentionRequestObject) (api.GetEnterpriseChatRetentionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	d, err := q(ctx).EnterpriseChatRetention(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetEnterpriseChatRetention200JSONResponse{DirectDays: intp(d)}, nil
}

func (s *Server) UpdateEnterpriseChatRetention(ctx context.Context, req api.UpdateEnterpriseChatRetentionRequestObject) (api.UpdateEnterpriseChatRetentionResponseObject, error) {
	d := req.Body.DirectDays
	if err := retentionDays("direct_days", d); err != nil {
		return nil, err
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).SetEnterpriseChatRetention(ctx, db.SetEnterpriseChatRetentionParams{EnterpriseID: eid, Days: int32p(d)})
	if err != nil {
		return nil, internalError(err)
	}
	if !r.Ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners set its chat retention.")
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = map[string]any{"direct_days": d, "was": intp(r.Was)}
	return api.UpdateEnterpriseChatRetention200JSONResponse{DirectDays: d}, nil
}

// ExpireChat deletes the chat messages past their conversation's
// retention that no legal hold keeps, in batches, each audited by
// conversation and count, and says how many it deleted. For tests and
// RunChatExpiry.
func (s *Server) ExpireChat(ctx context.Context) (int64, error) {
	var total int64
	for {
		n, err := s.store.Queries().ExpireChat(ctx, db.ExpireChatParams{At: s.now(), Lim: chatExpiryBatch})
		total += n
		if err != nil || n < chatExpiryBatch {
			return total, err
		}
	}
}

// RunChatExpiry expires chat messages every interval until ctx ends.
func (s *Server) RunChatExpiry(ctx context.Context, every time.Duration) {
	for {
		var n int64
		if err := metrics.Run(ctx, "chat_expiry", func(ctx context.Context) (err error) { n, err = s.ExpireChat(ctx); return err }); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("chat: expiry", "err", err)
		} else if n > 0 {
			slog.Info("chat: expired", "messages", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
