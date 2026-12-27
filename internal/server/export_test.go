package server

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/ratelimit"
)

// SetLimiter gives a test's server rate limits.
func (s *Server) SetLimiter(l *ratelimit.Limiter) { s.limiter = l }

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
