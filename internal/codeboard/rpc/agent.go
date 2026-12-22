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
)

type agentService struct {
	codeboardv1connect.UnimplementedAgentServiceHandler
	agents *agents.Service
}

func (s *agentService) Register(ctx context.Context, req *codeboardv1.RegisterRequest) (*codeboardv1.RegisterResponse, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	reg, err := s.agents.Register(ctx, p, agents.RegisterInput{
		Credential: agentToken(ctx), Name: req.GetName(), Repo: req.GetRepo(), Branch: req.GetBranch(),
		Scopes: req.GetScopes(), Ephemeral: req.GetEphemeral(), NoSession: req.GetNoSession(),
	})
	if err != nil {
		return nil, agentServiceError(err)
	}
	out := &codeboardv1.RegisterResponse{Agent: agentMessage(reg.Agent), AgentToken: reg.Credential, Created: reg.Created}
	if reg.SessionID != uuid.Nil {
		out.SessionId = reg.SessionID.String()
	}
	return out, nil
}

// Heartbeat has nothing to do: the middleware verified the session, which
// records its liveness.
func (s *agentService) Heartbeat(ctx context.Context, _ *codeboardv1.HeartbeatRequest) (*codeboardv1.HeartbeatResponse, error) {
	if _, err := principal(ctx); err != nil {
		return nil, err
	}
	return &codeboardv1.HeartbeatResponse{}, nil
}

func (s *agentService) EndSession(ctx context.Context, _ *codeboardv1.EndSessionRequest) (*codeboardv1.EndSessionResponse, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.agents.EndSession(ctx, p); err != nil {
		return nil, agentServiceError(err)
	}
	return &codeboardv1.EndSessionResponse{}, nil
}

func (s *agentService) RotateCredential(ctx context.Context, _ *codeboardv1.RotateCredentialRequest) (*codeboardv1.RotateCredentialResponse, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	secret, err := s.agents.Rotate(ctx, p)
	if err != nil {
		return nil, agentServiceError(err)
	}
	return &codeboardv1.RotateCredentialResponse{AgentToken: secret}, nil
}

func (s *agentService) ListAgents(ctx context.Context, req *codeboardv1.ListAgentsRequest) (*codeboardv1.ListAgentsResponse, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	list, err := s.agents.ListOwn(ctx, p, req.GetIncludeRetired())
	if err != nil {
		return nil, agentServiceError(err)
	}
	out := &codeboardv1.ListAgentsResponse{Agents: make([]*codeboardv1.Agent, 0, len(list))}
	for _, a := range list {
		out.Agents = append(out.Agents, agentMessage(a))
	}
	return out, nil
}

func (s *agentService) RetireAgent(ctx context.Context, req *codeboardv1.RetireAgentRequest) (*codeboardv1.RetireAgentResponse, error) {
	p, err := principal(ctx)
	if err != nil {
		return nil, err
	}
	id, err := uuid.Parse(req.GetAgentId())
	if err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, "agent_id must be an agent id")
	}
	if err := s.agents.Retire(ctx, p, id); err != nil {
		return nil, agentServiceError(err)
	}
	return &codeboardv1.RetireAgentResponse{}, nil
}

func agentMessage(a agents.Agent) *codeboardv1.Agent {
	m := &codeboardv1.Agent{Id: a.ID.String(), Handle: a.Handle(), Name: a.Name, Serial: a.Serial, Repo: a.Repo,
		Branch: a.Branch, Ephemeral: a.Ephemeral, LiveSessions: a.LiveSessions}
	if !a.LastSeenAt.IsZero() {
		m.LastSeenAt = a.LastSeenAt.UTC().Format(time.RFC3339)
	}
	if a.RetiredAt != nil {
		m.RetiredAt = a.RetiredAt.UTC().Format(time.RFC3339)
	}
	return m
}

// agentServiceError maps the agent service's errors to Connect codes. Only
// the messages written here reach the caller.
func agentServiceError(err error) *connect.Error {
	var ae *agents.Error
	var ve *memory.ValidationError
	switch {
	case errors.As(err, &ae):
		return agentError(ae.Reason)
	case errors.As(err, &ve):
		return connect.NewError(connect.CodeInvalidArgument, ve.Msg)
	case errors.Is(err, memory.ErrNotFound):
		return connect.NewError(connect.CodeNotFound, "not found or not visible to you")
	case errors.Is(err, memory.ErrForbidden), errors.Is(err, memory.ErrInherited):
		return connect.NewError(connect.CodePermissionDenied, "reporting presence in a scope needs reader on it")
	}
	return connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
}
