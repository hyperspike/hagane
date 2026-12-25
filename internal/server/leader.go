package server

import (
	"context"
	"time"
)

// leader runs f while this process holds Postgres's session advisory lock
// named name, so that of every replica only one runs it: false, at once,
// when another holds it. The lock is on a connection of f's own, taken out
// of the pool and closed after, so it can't outlive f; if the connection
// is lost, f's context ends.
func (s *Server) leader(ctx context.Context, name string, f func(ctx context.Context) error) (bool, error) {
	pc, err := s.store.Pool.Acquire(ctx)
	if err != nil {
		return false, err
	}
	conn := pc.Hijack()
	defer conn.Close(context.WithoutCancel(ctx)) // which releases the lock
	var got bool
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, "hagane:"+name).Scan(&got); err != nil {
		return false, err
	}
	if !got {
		return false, nil
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := conn.Ping(ctx); err != nil && ctx.Err() == nil {
					cancel()
					return
				}
			}
		}
	}()
	err = f(ctx)
	cancel()
	<-watched // the connection is the watcher's until it's done
	return true, err
}
