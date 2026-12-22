package rpc

import (
	"context"
	"errors"
	"time"

	"connectrpc.com/connect/v2"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

// DefaultStreamHeartbeat is under common proxy idle timeouts (60 s in
// ingress-nginx).
const DefaultStreamHeartbeat = 25 * time.Second

type signalService struct {
	codeboardv1connect.UnimplementedSignalServiceHandler
	signals   *signals.Service
	agents    *agents.Service
	hub       *signals.Hub
	heartbeat time.Duration
}

// Subscribe replays the agent's unacknowledged deliveries after the cursor,
// then sends new ones as the hub wakes it. Every read is an RLS-bound
// inbox query as the subscriber; the wake-up itself says nothing.
func (s *signalService) Subscribe(ctx context.Context, req *codeboardv1.SubscribeRequest, stream codeboardv1connect.SignalServiceSubscribeServerStream) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	if p.AgentID == uuid.Nil || p.SessionID == uuid.Nil {
		return agentError(agents.ReasonSessionOther)
	}
	if s.hub == nil {
		return connect.NewError(connect.CodeUnavailable, "signal delivery is not running")
	}
	sub, err := s.hub.Subscribe()
	if err != nil {
		return connect.NewError(connect.CodeUnavailable, "server is draining; reconnect")
	}
	defer sub.Close()
	cursor := max(req.GetAfter(), 0)
	flush := func() error {
		for {
			list, err := s.signals.Inbox(ctx, p, signals.InboxQuery{After: cursor, Limit: 200})
			if err != nil {
				return err
			}
			for _, sig := range list {
				if err := stream.Send(&codeboardv1.SubscribeResponse{Event: &codeboardv1.SubscribeResponse_Signal{
					Signal: signalMessage(sig)}}); err != nil {
					return err
				}
				cursor = sig.Seq
			}
			if len(list) < 200 {
				return nil
			}
		}
	}
	if err := flush(); err != nil {
		return streamError(ctx, err)
	}
	tick := time.NewTicker(s.heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-sub.Done:
			return connect.NewError(connect.CodeUnavailable, "server is draining; reconnect")
		case <-sub.C:
		case <-tick.C:
			// An open stream keeps the session live.
			if err := s.agents.TouchSession(ctx, p); err != nil {
				return streamError(ctx, err)
			}
			if err := stream.Send(&codeboardv1.SubscribeResponse{Event: &codeboardv1.SubscribeResponse_Heartbeat{
				Heartbeat: &codeboardv1.Heartbeat{At: time.Now().UTC().Format(time.RFC3339)}}}); err != nil {
				return nil
			}
		}
		if err := flush(); err != nil {
			return streamError(ctx, err)
		}
	}
}

func (s *signalService) Ack(ctx context.Context, req *codeboardv1.AckRequest) (*codeboardv1.AckResponse, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(req.GetIds()))
	for _, raw := range req.GetIds() {
		id, err := uuid.Parse(raw)
		if err != nil {
			return nil, connect.NewError(connect.CodeInvalidArgument, "ids must be signal ids")
		}
		ids = append(ids, id)
	}
	acked, err := s.signals.Ack(ctx, p, ids)
	if err != nil {
		return nil, agentServiceError(err)
	}
	out := &codeboardv1.AckResponse{Acknowledged: make([]string, 0, len(acked))}
	for _, id := range acked {
		out.Acknowledged = append(out.Acknowledged, id.String())
	}
	return out, nil
}

// streamError ends a stream: quietly when the client left, with the
// agent reason when the session ended, and as internal otherwise.
func streamError(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return nil
	}
	var ve *memory.ValidationError
	if errors.As(err, &ve) {
		return connect.NewError(connect.CodeInvalidArgument, ve.Msg)
	}
	return agentServiceError(err)
}

func signalMessage(s signals.Signal) *codeboardv1.Signal {
	m := &codeboardv1.Signal{Id: s.ID.String(), Seq: s.Seq, Scope: s.Scope, ToKind: s.ToKind, ToThisSession: s.ToSession,
		Subject: s.Subject, Body: s.Body, SentAt: s.SentAt.UTC().Format(time.RFC3339),
		ExpiresAt: s.ExpiresAt.UTC().Format(time.RFC3339),
		From:      &codeboardv1.Sender{Person: s.From.Person, Name: s.From.Name, Agent: s.From.Agent}}
	if s.ReplyTo != nil {
		m.ReplyTo = s.ReplyTo.String()
	}
	if s.From.AgentID != nil {
		m.From.AgentId = s.From.AgentID.String()
	}
	if s.From.SessionID != nil {
		m.From.SessionId = s.From.SessionID.String()
	}
	return m
}
