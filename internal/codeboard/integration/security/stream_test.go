package security

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	connectrpc "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
	"github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1/codeboardv1connect"
	"github.com/hyperspike/hagane/internal/codeboard/server"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

// serveSignals serves with the signal hub running and a fast heartbeat.
func (w *world) serveSignals() (string, *server.Server) {
	w.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	h := server.New(server.Options{Pool: w.db.App, Search: w.srch, RatePerSecond: -1, DisablePortal: true,
		SignalHeartbeat: 200 * time.Millisecond})
	h.Start(ctx)
	srv := httptest.NewServer(h)
	w.t.Cleanup(func() { srv.Close(); cancel() })
	return srv.URL, h
}

func signalRPC(url string, h agentHeaders) codeboardv1connect.SignalServiceClient {
	return codeboardv1connect.NewSignalServiceClient(connectrpc.NewClient(connecthttp.NewTransport(h, url+"/rpc")))
}

// streamed collects a stream's signals in the background.
type streamed struct {
	signals chan *codeboardv1.Signal
	done    chan error
}

func subscribe(t *testing.T, ctx context.Context, c codeboardv1connect.SignalServiceClient, after int64) *streamed {
	t.Helper()
	st, err := c.Subscribe(ctx, &codeboardv1.SubscribeRequest{After: after})
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	out := &streamed{signals: make(chan *codeboardv1.Signal, 100), done: make(chan error, 1)}
	go func() {
		defer func() { _ = st.Close() }()
		for {
			res, err := st.Receive()
			if err != nil {
				out.done <- err
				return
			}
			if s := res.GetSignal(); s != nil {
				out.signals <- s
			}
		}
	}()
	return out
}

func (s *streamed) next(t *testing.T, within time.Duration) *codeboardv1.Signal {
	t.Helper()
	select {
	case sig := <-s.signals:
		return sig
	case err := <-s.done:
		t.Fatalf("stream ended: %v", err)
	case <-time.After(within):
	}
	return nil
}

func (s *streamed) none(t *testing.T, within time.Duration) {
	t.Helper()
	select {
	case sig := <-s.signals:
		t.Errorf("unexpected signal %q from %s", sig.GetSubject(), sig.GetFrom().GetAgent())
	case <-time.After(within):
	}
}

// TestSignalStreamIsolation: a subscriber receives only its own agent's
// deliveries, live and on replay after reconnect, and a tampered cursor
// reveals nothing; a stream needs the agent's credential and session.
func TestSignalStreamIsolation(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url, _ := w.serveSignals()
	svc := signals.New(w.db.App)
	const payments, billing = "acme/platform/payments", "acme/platform/billing"
	laptop := w.register(w.paymentsWriter, "laptop", payments)
	desktop := w.register(w.paymentsWriter, "desktop", payments)
	maint := w.register(w.paymentsMaint, "maint", payments)
	billingAgent := w.register(w.billingWriter, "billing", billing)
	billingPeer := w.register(w.billingWriter, "billing-peer", billing)
	writerPAT := w.token(w.paymentsWriter)

	for name, h := range map[string]agentHeaders{
		"no agent":                {token: writerPAT},
		"no session":              {token: writerPAT, agent: laptop.token},
		"another agent's session": {token: writerPAT, agent: laptop.token, session: desktop.session.String()},
		"another principal's PAT": {token: w.token(w.billingWriter), agent: laptop.token, session: laptop.session.String()},
	} {
		st, err := signalRPC(url, h).Subscribe(ctx, &codeboardv1.SubscribeRequest{})
		if err == nil {
			_, err = st.Receive()
		}
		if connectrpc.CodeOf(err) != connectrpc.CodeUnauthenticated {
			t.Errorf("subscribe with %s: %v", name, err)
		}
	}

	lap := subscribe(t, ctx, signalRPC(url, agentHeaders{token: writerPAT, agent: laptop.token, session: laptop.session.String()}), 0)
	// A billing signal, a signal for the same person's other agent, and
	// one for the laptop: only the last arrives.
	if _, err := svc.Send(ctx, w.as(w.billingWriter, billingAgent), signals.SendInput{Scope: billing, To: billingPeer.handle, Subject: "billing secret"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: payments, To: desktop.handle, Subject: "for desktop"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: payments, To: laptop.handle, Subject: "for laptop"}); err != nil {
		t.Fatal(err)
	}
	got := lap.next(t, 5*time.Second)
	if got == nil || got.GetSubject() != "for laptop" || got.GetFrom().GetAgent() != maint.handle {
		t.Fatalf("live delivery: %v", got)
	}
	lap.none(t, 600*time.Millisecond)
	cursor := got.GetSeq()
	cancel()

	// Reconnect: replay from 0 returns the laptop's unacknowledged signal
	// only; from the cursor, nothing.
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	h := agentHeaders{token: writerPAT, agent: laptop.token, session: laptop.session.String()}
	replay := subscribe(t, ctx2, signalRPC(url, h), 0)
	if got := replay.next(t, 5*time.Second); got == nil || got.GetSubject() != "for laptop" {
		t.Fatalf("replay: %v", got)
	}
	replay.none(t, 600*time.Millisecond)
	resumed := subscribe(t, ctx2, signalRPC(url, h), cursor)
	resumed.none(t, 600*time.Millisecond)
	// Tampered cursors: negative, and one below other agents' seqs.
	for _, after := range []int64{-1 << 62, cursor - 2, 1} {
		st := subscribe(t, ctx2, signalRPC(url, h), after)
		got := 0
		for got <= 1 {
			sig := st.next(t, 600*time.Millisecond)
			if sig == nil {
				break
			}
			got++
			if sig.GetSubject() != "for laptop" {
				t.Errorf("cursor %d revealed %q", after, sig.GetSubject())
			}
		}
		if got != 1 {
			t.Errorf("cursor %d: %d deliveries, want the laptop's one, once", after, got)
		}
	}
	// Acknowledged signals are not replayed.
	if _, err := signalRPC(url, agentHeaders{token: writerPAT, agent: laptop.token}).Ack(ctx2, &codeboardv1.AckRequest{Ids: []string{got.GetId()}}); err != nil {
		t.Fatal(err)
	}
	subscribe(t, ctx2, signalRPC(url, h), 0).none(t, 600*time.Millisecond)
}

// TestSignalStreamLifecycle: an open stream keeps its session live, sends
// heartbeats, ends with the agent reason when the session ends, and ends
// with UNAVAILABLE when the server drains.
func TestSignalStreamLifecycle(t *testing.T) {
	w := newWorld(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url, srv := w.serveSignals()
	const payments = "acme/platform/payments"
	laptop := w.register(w.paymentsWriter, "laptop", payments)
	writerPAT := w.token(w.paymentsWriter)
	h := agentHeaders{token: writerPAT, agent: laptop.token, session: laptop.session.String()}

	st, err := signalRPC(url, h).Subscribe(ctx, &codeboardv1.SubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	beats := 0
	for beats < 2 {
		res, err := st.Receive()
		if err != nil {
			t.Fatalf("heartbeat: %v", err)
		}
		if res.GetHeartbeat() != nil {
			beats++
		}
	}
	// The stream touched the session.
	var age time.Duration
	if err := w.db.Admin.QueryRow(ctx, "SELECT extract(epoch FROM now() - last_seen_at) * interval '1 second' FROM agent_sessions WHERE id = $1",
		laptop.session).Scan(&age); err == nil && age > time.Minute {
		t.Errorf("session not kept live: last seen %v ago", age)
	}
	// End the session elsewhere: the stream ends with the reason.
	if err := agents.New(w.db.App).EndSession(ctx, w.as(w.paymentsWriter, laptop)); err != nil {
		t.Fatal(err)
	}
	for {
		_, err := st.Receive()
		if err == nil {
			continue
		}
		var ce *connectrpc.Error
		if !errors.As(err, &ce) || ce.Code() != connectrpc.CodeUnauthenticated {
			t.Fatalf("stream after session end: %v", err)
		}
		break
	}

	// Draining ends live streams with UNAVAILABLE and refuses new ones.
	fresh := w.register(w.paymentsWriter, "desktop", payments)
	h2 := agentHeaders{token: writerPAT, agent: fresh.token, session: fresh.session.String()}
	st2, err := signalRPC(url, h2).Subscribe(ctx, &codeboardv1.SubscribeRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st2.Receive(); err != nil {
		t.Fatalf("first event: %v", err)
	}
	srv.Drain()
	for {
		_, err := st2.Receive()
		if err == nil {
			continue
		}
		if connectrpc.CodeOf(err) != connectrpc.CodeUnavailable {
			t.Fatalf("stream after drain: %v", err)
		}
		break
	}
}
