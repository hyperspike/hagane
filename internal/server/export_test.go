package server

import "github.com/hyperspike/hagane/internal/ratelimit"

// SetLimiter gives a test's server rate limits.
func (s *Server) SetLimiter(l *ratelimit.Limiter) { s.limiter = l }
