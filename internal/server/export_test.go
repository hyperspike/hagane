package server

import (
	"context"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/ratelimit"
)

// SetLimiter gives a test's server rate limits.
func (s *Server) SetLimiter(l *ratelimit.Limiter) { s.limiter = l }

// SetPlanningSource replaces what enters a repo's planning file, for a
// test of a rewrite whose planning can't be read.
func (s *Server) SetPlanningSource(f func(ctx context.Context, repo uuid.UUID, branch string) (*GraphPlanning, error)) {
	s.planningFrom = f
}
