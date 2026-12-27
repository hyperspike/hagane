package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// Ops is the operations listener's handler: /metrics, /healthz (the
// process is up) and /readyz (ready checks what serving needs, such as the
// database). /readyz?write=1 is also not ready while the process can't
// write (maintenance mode), for a load balancer that sends writes
// elsewhere; plain /readyz stays ready, as reads are served.
func Ops(ready func(context.Context) error) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if err := ready(ctx); err != nil {
			slog.Warn("not ready", "err", err)
			http.Error(w, "not ready\n", http.StatusServiceUnavailable)
			return
		}
		if r.URL.Query().Get("write") == "1" && modeNow.Load() > 0 {
			http.Error(w, "not writable: in maintenance\n", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
	return mux
}

// Serve serves Ops on addr (HAGANE_METRICS_LISTEN) until ctx ends. It
// listens before returning, so a bad address fails startup.
func Serve(ctx context.Context, addr string, ready func(context.Context) error) error {
	lis, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	hs := &http.Server{Handler: Ops(ready), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	go func() {
		if err := hs.Serve(lis); !errors.Is(err, http.ErrServerClosed) {
			slog.Error("operations listener", "err", err)
		}
	}()
	slog.Info("operations listener", "addr", lis.Addr().String(), "paths", "/metrics /healthz /readyz")
	return nil
}
