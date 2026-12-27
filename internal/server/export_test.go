package server

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/jira"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/slack"
)

// SetJira points a test's server at a fake Atlassian.
func (s *Server) SetJira(c jira.Client) { s.jira = c }

// SetSlack gives a test's server a Slack app.
func (s *Server) SetSlack(a slack.App) { s.slack = a }

// SetLimiter gives a test's server rate limits.
func (s *Server) SetLimiter(l *ratelimit.Limiter) { s.limiter = l }

// SetIssuer gives a test's server Hagane's issuer, for git tokens.
func (s *Server) SetIssuer(i *issuer.Issuer) { s.issuer = i }

// SetPlanningSource replaces what enters a repo's planning file, for a
// test of a rewrite whose planning can't be read.
func (s *Server) SetPlanningSource(f func(ctx context.Context, repo uuid.UUID, branch string) (*GraphPlanning, error)) {
	s.planningFrom = f
}

// AuthCached is whether this process keeps an answer for secret.
func (s *Server) AuthCached(secret string) bool {
	_, ok := s.auth.cred(hashSecret(secret), s.now())
	return ok
}

// RepoCached is whether this process keeps repo id's row.
func (s *Server) RepoCached(id uuid.UUID) bool {
	_, ok := s.auth.repo(id, s.now())
	return ok
}

// SetMaintenance puts a test's server in w's maintenance mode.
func (s *Server) SetMaintenance(w *maintenance.Watcher) { s.maint = w }
