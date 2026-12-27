package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/version"
)

// startProcess checks the schema is one this binary may serve
// (store.CheckSchema), then says every 30 seconds that this process is
// running, and what it is, for the pre-flight check
// (docs/design/maintenance-and-upgrades.md, part 2). kind is serve or
// registry. The returned func says it has stopped.
func startProcess(ctx context.Context, pool *pgxpool.Pool, kind string) (func(), error) {
	s, err := store.CheckSchema(ctx, pool)
	if err != nil {
		return nil, err
	}
	host, _ := os.Hostname()
	p := store.Process{ID: uuid.NewString(), Kind: kind, Host: host, Release: version.Release,
		Revision: version.Revision(), Schema: store.Latest(), StartedAt: time.Now()}
	slog.Info("hagane", "version", version.String(), "schema", s.Version, "built_for", p.Schema)
	if err := store.Heartbeat(ctx, pool, p); err != nil {
		return nil, err
	}
	hctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(store.HeartbeatEvery)
		defer t.Stop()
		for {
			select {
			case <-hctx.Done():
				return
			case <-t.C:
				if err := store.Heartbeat(hctx, pool, p); err != nil && hctx.Err() == nil {
					slog.Warn("process heartbeat", "err", err)
				}
			}
		}
	}()
	return func() {
		cancel()
		<-done
		gctx, gcancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer gcancel()
		_ = store.Gone(gctx, pool, p.ID)
	}, nil
}
