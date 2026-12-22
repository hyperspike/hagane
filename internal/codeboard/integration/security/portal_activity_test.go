package security

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/memory"
	portalpkg "github.com/hyperspike/hagane/internal/codeboard/portal"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/server"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

// The portal's signals and agent activity (docs/decisions/web-ui.md, "Live
// signals and agent activity"): a person sees the delivery status of
// signals sent to their own agents, never a subject or body, only from a
// browser session, and the live stream ends with the session.

const paymentsScope = "acme/platform/payments"

// servePortalLive runs the server with the signal hub started, a fast
// heartbeat, and a short stream lifetime.
func (w *world) servePortalLive(cfg portalpkg.Config) (string, *server.Server) {
	w.t.Helper()
	cfg.RatePerSecond = -1
	cfg.LoginRatePerMinute = -1
	if cfg.StreamLifetime == 0 {
		cfg.StreamLifetime = 20 * time.Second
	}
	ctx, cancel := context.WithCancel(context.Background())
	h := server.New(server.Options{Pool: w.db.App, Search: w.srch, RatePerSecond: -1, Portal: cfg, Logger: testLogger(),
		SignalHeartbeat: 200 * time.Millisecond})
	h.Start(ctx)
	srv := httptest.NewServer(h)
	w.t.Cleanup(func() { srv.Close(); cancel() })
	return srv.URL, h
}

// activityTraffic registers an agent for the payments maintainer and sends
// it a signal from the writer's agent every interval until the test ends,
// for the browser scenario. It returns the recipient's handle and a secret
// that every subject and body contains.
func (w *world) activityTraffic(every time.Duration) (handle, secret string) {
	w.t.Helper()
	to := w.register(w.paymentsMaint, "maint-laptop", paymentsScope)
	from := w.as(w.paymentsWriter, w.register(w.paymentsWriter, "writer", paymentsScope))
	secret = "zebrasecret" + uuid.NewString()[:8]
	svc := signals.New(w.db.App)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			_, _ = svc.Send(ctx, from, signals.SendInput{Scope: paymentsScope, To: to.handle, Subject: secret, Body: secret})
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	w.t.Cleanup(func() { cancel(); <-done })
	return to.handle, secret
}

// sseEvent is one Server-Sent Event.
type sseEvent struct{ name, id, data string }

// sseStream reads a live stream in the background.
type sseStream struct {
	t      *testing.T
	events chan sseEvent
	done   chan struct{}
	cancel context.CancelFunc
	hdr    http.Header
	mu     sync.Mutex
	raw    strings.Builder
}

// openStream opens the activity stream with the browser's cookies. A
// refused stream returns its response instead, validated like any other.
func (b *pbrowser) openStream(query string, hdr ...string) (*sseStream, *resp) {
	b.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	u := b.base + b.apiRoot() + "/signals/stream"
	if query != "" {
		u += "?" + query
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Accept", "text/event-stream")
	setHeaders(req, hdr)
	r, err := b.c.Do(req)
	if err != nil {
		cancel()
		b.t.Fatal(err)
	}
	if r.StatusCode != http.StatusOK {
		defer cancel()
		defer func() { _ = r.Body.Close() }()
		var sb strings.Builder
		sc := bufio.NewScanner(r.Body)
		for sc.Scan() {
			sb.WriteString(sc.Text())
		}
		body := []byte(sb.String())
		b.checkAPIResponse(req, r, body)
		return nil, &resp{r.StatusCode, string(body), r.Header}
	}
	if ct := r.Header.Get("Content-Type"); ct != "text/event-stream" {
		b.t.Errorf("stream Content-Type %q", ct)
	}
	if csp := r.Header.Get("Content-Security-Policy"); csp != apiCSP {
		b.t.Errorf("stream CSP %q", csp)
	}
	if cc := r.Header.Get("Cache-Control"); cc != "no-store" {
		b.t.Errorf("stream Cache-Control %q", cc)
	}
	s := &sseStream{t: b.t, events: make(chan sseEvent, 1000), done: make(chan struct{}), cancel: cancel, hdr: r.Header}
	go func() {
		defer close(s.done)
		defer func() { _ = r.Body.Close() }()
		sc := bufio.NewScanner(r.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			s.mu.Lock()
			s.raw.WriteString(line + "\n")
			s.mu.Unlock()
			switch {
			case line == "":
				if ev.name != "" {
					s.events <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "id: "):
				ev.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	b.t.Cleanup(func() { s.close() })
	return s, nil
}

func (s *sseStream) close() { s.cancel(); <-s.done }

// body is everything read so far; every event in it must match its schema.
func (s *sseStream) body() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.raw.String()
}

// next returns the next event named name, skipping others, or fails.
func (s *sseStream) next(name string, within time.Duration) sseEvent {
	s.t.Helper()
	deadline := time.After(within)
	for {
		select {
		case ev := <-s.events:
			if ev.name == name {
				return ev
			}
		case <-s.done:
			// Drain what was read before the end.
			select {
			case ev := <-s.events:
				if ev.name == name {
					return ev
				}
				continue
			default:
			}
			s.t.Fatalf("stream ended before a %q event:\n%s", name, s.body())
		case <-deadline:
			s.t.Fatalf("no %q event within %s:\n%s", name, within, s.body())
		}
	}
}

// noDelivery fails if a delivery event arrives within d (heartbeats are
// fine).
func (s *sseStream) noDelivery(d time.Duration) {
	s.t.Helper()
	deadline := time.After(d)
	for {
		select {
		case ev := <-s.events:
			if ev.name == "delivery" {
				s.t.Fatalf("unexpected delivery: %s", ev.data)
			}
		case <-s.done:
			return
		case <-deadline:
			return
		}
	}
}

// ended waits for the stream to close and checks the whole body against
// the contract.
func (s *sseStream) ended(within time.Duration) {
	s.t.Helper()
	select {
	case <-s.done:
	case <-time.After(within):
		s.t.Fatalf("stream still open after %s", within)
	}
	if err := eventStreamError(s.body()); err != nil {
		s.t.Errorf("contract: %v", err)
	}
}

func eventData[T any](t *testing.T, ev sseEvent) T {
	t.Helper()
	var v T
	if err := json.Unmarshal([]byte(ev.data), &v); err != nil {
		t.Fatalf("decode %s event %q: %v", ev.name, ev.data, err)
	}
	return v
}

// sendTo sends a signal from the maintainer's agent.
func sendTo(t *testing.T, w *world, from memory.Principal, to string, subject, body string) signals.Sent {
	t.Helper()
	sent, err := signals.New(w.db.App).Send(context.Background(), from, signals.SendInput{Scope: paymentsScope, To: to,
		Subject: subject, Body: body})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	return sent
}

// TestPortalActivityIsolation: delivery status reaches only the recipient
// agent's own person, never carries the subject or body, follows scope
// access, and reports acknowledgements live.
func TestPortalActivityIsolation(t *testing.T) {
	w := newWorld(t)
	url, _ := w.servePortalLive(portalpkg.Config{})
	laptop := w.register(w.paymentsWriter, "laptop", paymentsScope)
	desktop := w.register(w.paymentsWriter, "desktop", paymentsScope)
	maint := w.register(w.paymentsMaint, "maint", paymentsScope)
	w.register(w.paymentsReader, "reader", paymentsScope)
	w.register(w.billingWriter, "billing", "acme/platform/billing")
	sender := w.as(w.paymentsMaint, maint)

	writer := w.browser(url, w.paymentsWriter)
	others := map[string]*pbrowser{
		"another reader of the scope":    w.browser(url, w.paymentsReader),
		"another scope's writer":         w.browser(url, w.billingWriter),
		"the sender's person":            w.browser(url, w.paymentsMaint),
		"another tenant":                 w.browser(url, w.globexOwner),
		"the org owner (cascading role)": w.browser(url, w.owner),
	}
	ws, _ := writer.openStream("")
	agentsEv := eventData[apigen.AgentList](t, ws.next("agents", 5*time.Second))
	handles := map[string]bool{}
	for _, a := range agentsEv.Agents {
		if !a.Own {
			t.Errorf("agents event lists another person's agent %s", a.Handle)
		}
		handles[a.Handle] = true
	}
	if !handles[laptop.handle] || !handles[desktop.handle] || len(handles) != 2 {
		t.Errorf("agents event: %v, want laptop and desktop", handles)
	}
	otherStreams := map[string]*sseStream{}
	for name, b := range others {
		s, _ := b.openStream("")
		s.next("agents", 5*time.Second)
		otherStreams[name] = s
	}

	sent := sendTo(t, w, sender, desktop.handle, "zebra-subject", "zebra-body")
	ev := ws.next("delivery", 5*time.Second)
	d := eventData[apigen.SignalDelivery](t, ev)
	if d.SignalId != sent.ID || d.Agent != desktop.handle || d.AgentId != desktop.id || d.Scope != paymentsScope ||
		d.From.Agent != maint.handle || d.ToKind != apigen.ToAgent || !d.AckedAt.IsZero() || ev.id == "" {
		t.Errorf("delivery event: id %q %+v", ev.id, d)
	}
	if strings.Contains(ws.body(), "zebra") {
		t.Errorf("the stream carries signal text:\n%s", ws.body())
	}
	for name, s := range otherStreams {
		s.noDelivery(time.Second)
		if strings.Contains(s.body(), sent.ID.String()) {
			t.Errorf("%s's stream mentions the signal", name)
		}
	}

	// The list: the same delivery, newest first, no text.
	r := writer.apiGet("/signals/deliveries")
	page := decode[apigen.DeliveryPage](t, r)
	if r.Status != 200 || len(page.Deliveries) != 1 || page.Cursor != d.Seq || page.Deliveries[0].SignalId != sent.ID {
		t.Fatalf("writer's deliveries: %d %+v", r.Status, page)
	}
	if r.has("zebra") {
		t.Error("the delivery list carries signal text")
	}
	for name, b := range others {
		if p := decode[apigen.DeliveryPage](t, b.apiGet("/signals/deliveries")); len(p.Deliveries) != 0 {
			t.Errorf("%s lists %d deliveries", name, len(p.Deliveries))
		}
	}

	// A scope broadcast reaches both of the writer's agents: two rows.
	sendTo(t, w, sender, "scope", "zebra-broadcast", "")
	got := map[string]bool{}
	for range 2 {
		got[eventData[apigen.SignalDelivery](t, ws.next("delivery", 5*time.Second)).Agent] = true
	}
	if !got[laptop.handle] || !got[desktop.handle] {
		t.Errorf("broadcast deliveries: %v", got)
	}

	// The recipient acknowledges: the stream reports it, without an id.
	if _, err := signals.New(w.db.App).Ack(context.Background(), w.as(w.paymentsWriter, desktop), []uuid.UUID{sent.ID}); err != nil {
		t.Fatal(err)
	}
	for {
		ev := ws.next("delivery", 5*time.Second)
		u := eventData[apigen.SignalDelivery](t, ev)
		if u.SignalId == sent.ID && u.AgentId == desktop.id {
			if u.AckedAt.IsZero() || ev.id != "" {
				t.Errorf("acknowledgement event: id %q %+v", ev.id, u)
			}
			break
		}
	}

	// Resume: Last-Event-ID replays what came after it, and wins over after.
	rs, _ := writer.openStream("after=999999999", "Last-Event-ID", ev.id)
	if re := eventData[apigen.SignalDelivery](t, rs.next("delivery", 5*time.Second)); re.Seq <= d.Seq {
		t.Errorf("resume replayed seq %d, want after %d", re.Seq, d.Seq)
	}
	rs.close()

	// Losing the scope hides its deliveries, in the list and the stream.
	if _, err := w.db.Admin.Exec(context.Background(), "DELETE FROM scope_members WHERE principal_id = $1", w.paymentsWriter.ID); err != nil {
		t.Fatal(err)
	}
	if p := decode[apigen.DeliveryPage](t, writer.apiGet("/signals/deliveries")); len(p.Deliveries) != 0 {
		t.Errorf("after losing the scope: %d deliveries", len(p.Deliveries))
	}

	ws.close()
	if err := eventStreamError(ws.body()); err != nil {
		t.Errorf("contract: %v", err)
	}
}

// TestPortalActivityNeedsBrowser: bearer tokens list agents but never see
// delivery status or open the stream, even beside a valid session cookie;
// under raw SQL the database function answers only a portal call with no
// agent acting.
func TestPortalActivityNeedsBrowser(t *testing.T) {
	w := newWorld(t)
	url, _ := w.servePortalLive(portalpkg.Config{})
	laptop := w.register(w.paymentsWriter, "laptop", paymentsScope)
	desktop := w.register(w.paymentsWriter, "desktop", paymentsScope)
	maint := w.register(w.paymentsMaint, "maint", paymentsScope)
	sent := sendTo(t, w, w.as(w.paymentsMaint, maint), laptop.handle, "s", "b")
	tok := w.token(w.paymentsWriter)

	b, auth := bearerBrowser(t, url, tok)
	wantAPIError(t, "bearer deliveries", b.apiGet("/signals/deliveries", auth...), http.StatusForbidden, apigen.ErrorErrorForbidden)
	if _, r := b.openStream("", auth...); r == nil {
		t.Fatal("a bearer token opened the stream")
	} else {
		wantAPIError(t, "bearer stream", *r, http.StatusForbidden, apigen.ErrorErrorForbidden)
	}
	r := b.apiGet("/agents", auth...)
	list := decode[apigen.AgentList](t, r)
	if r.Status != 200 || len(list.Agents) != 2 {
		t.Errorf("bearer agents: %d %+v", r.Status, list)
	}
	// Beside a valid session the bearer token still decides.
	sb := w.browser(url, w.paymentsWriter)
	wantAPIError(t, "bearer beside a cookie", sb.apiGet("/signals/deliveries", auth...), http.StatusForbidden, apigen.ErrorErrorForbidden)
	if p := decode[apigen.DeliveryPage](t, sb.apiGet("/signals/deliveries")); len(p.Deliveries) != 1 {
		t.Errorf("the session itself: %+v", p)
	}
	// Scoped agent listing follows scope access.
	if r := b.apiGet("/agents?scope=acme/platform/billing", auth...); r.Status == 200 {
		t.Errorf("agents of a scope the caller cannot read: %s", r.Body)
	}
	if l := decode[apigen.AgentList](t, sb.apiGet("/agents?scope="+paymentsScope)); len(l.Agents) != 3 {
		t.Errorf("agents present in payments: %+v", l.Agents)
	}

	n := func(p memory.Principal, method string, agent uuid.UUID) int {
		t.Helper()
		var c int
		if err := w.asAppMethod(p, method, func(tx pgx.Tx) error {
			if agent != uuid.Nil {
				if _, err := tx.Exec(context.Background(), "SELECT set_config('app.agent_id', $1, true)", agent.String()); err != nil {
					return err
				}
			}
			return tx.QueryRow(context.Background(), "SELECT count(*) FROM cb_portal_deliveries(0, 0, 200) WHERE signal_id = $1", sent.ID).Scan(&c)
		}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	for name, c := range map[string]struct {
		p      memory.Principal
		method string
		agent  uuid.UUID
		want   int
	}{
		"the recipient's person in the portal":   {w.paymentsWriter, memory.AuthPortal, uuid.Nil, 1},
		"the recipient's person with a PAT":      {w.paymentsWriter, memory.AuthPAT, uuid.Nil, 0},
		"the recipient's person over OAuth":      {w.paymentsWriter, memory.AuthOAuth, uuid.Nil, 0},
		"the recipient agent itself":             {w.paymentsWriter, memory.AuthPAT, laptop.id, 0},
		"a sibling agent claiming a portal call": {w.paymentsWriter, memory.AuthPortal, desktop.id, 0},
		"the sender in the portal":               {w.paymentsMaint, memory.AuthPortal, uuid.Nil, 0},
		"another tenant in the portal":           {w.globexOwner, memory.AuthPortal, uuid.Nil, 0},
		"no principal":                           {memory.Principal{}, memory.AuthPortal, uuid.Nil, 0},
	} {
		if got := n(c.p, c.method, c.agent); got != c.want {
			t.Errorf("%s: %d rows, want %d", name, got, c.want)
		}
	}
	// The function exposes no signal text, whatever the caller.
	var cols []string
	if err := w.asAppMethod(w.paymentsWriter, memory.AuthPortal, func(tx pgx.Tx) error {
		rows, err := tx.Query(context.Background(), "SELECT * FROM cb_portal_deliveries(0, 0, 1)")
		if err != nil {
			return err
		}
		defer rows.Close()
		for _, f := range rows.FieldDescriptions() {
			cols = append(cols, f.Name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, c := range cols {
		if c == "subject" || c == "body" || c == "attribution" {
			t.Errorf("cb_portal_deliveries returns %s", c)
		}
	}
	// The table policies are unchanged: a principal-only call sees no
	// deliveries directly.
	if got := w.count(portal(w.paymentsWriter), "SELECT count(*) FROM signal_deliveries WHERE signal_id = $1", sent.ID); got != 0 {
		t.Errorf("a portal call reads signal_deliveries directly: %d", got)
	}
}

// TestPortalActivityStreamEnds: a stream ends at sign-out, at idle or
// absolute expiry, for a disabled principal, at its lifetime and when the
// server drains; it never extends the session; and one session holds at
// most a few streams.
func TestPortalActivityStreamEnds(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	url, h := w.servePortalLive(portalpkg.Config{MaxStreamsPerSession: 2})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := w.db.Admin.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	wantEnd := func(t *testing.T, s *sseStream, reason apigen.StreamEndReason) {
		t.Helper()
		if e := eventData[apigen.StreamEnd](t, s.next("end", 5*time.Second)); e.Reason != reason {
			t.Errorf("end reason %q, want %q", e.Reason, reason)
		}
		s.ended(5 * time.Second)
	}

	t.Run("sign-out", func(t *testing.T) {
		b := w.browser(url, w.paymentsWriter)
		s, _ := b.openStream("")
		s.next("agents", 5*time.Second)
		start := time.Now()
		if r := b.post(pbase+"/logout", nil); r.Status != http.StatusSeeOther {
			t.Fatalf("logout: %d", r.Status)
		}
		wantEnd(t, s, apigen.EndSession)
		if time.Since(start) > 2*time.Second {
			t.Errorf("the stream outlived sign-out by %s", time.Since(start))
		}
	})
	t.Run("sign-out elsewhere (another replica)", func(t *testing.T) {
		b := w.browser(url, w.paymentsReader)
		s, _ := b.openStream("")
		s.next("agents", 5*time.Second)
		exec(`UPDATE portal_sessions SET revoked_at = now() WHERE principal_id = $1`, w.paymentsReader.ID)
		wantEnd(t, s, apigen.EndSession)
	})
	t.Run("idle timeout", func(t *testing.T) {
		b := w.browser(url, w.billingWriter)
		s, _ := b.openStream("")
		s.next("heartbeat", 5*time.Second)
		exec(`UPDATE portal_sessions SET last_seen_at = now() - interval '31 minutes' WHERE principal_id = $1`, w.billingWriter.ID)
		wantEnd(t, s, apigen.EndSession)
		wantAPIError(t, "after idle expiry", b.apiGet("/session"), http.StatusUnauthorized, apigen.ErrorErrorUnauthenticated)
	})
	t.Run("absolute timeout", func(t *testing.T) {
		b := w.browser(url, w.teamReader)
		s, _ := b.openStream("")
		s.next("agents", 5*time.Second)
		exec(`UPDATE portal_sessions SET expires_at = now() - interval '1 second' WHERE principal_id = $1`, w.teamReader.ID)
		wantEnd(t, s, apigen.EndSession)
	})
	t.Run("disabled principal", func(t *testing.T) {
		b := w.browser(url, w.orgOnly)
		s, _ := b.openStream("")
		s.next("agents", 5*time.Second)
		exec(`UPDATE principals SET disabled_at = now() WHERE id = $1`, w.orgOnly.ID)
		wantEnd(t, s, apigen.EndSession)
	})
	t.Run("never extends the session", func(t *testing.T) {
		b := w.browser(url, w.teamMaintainer)
		exec(`UPDATE portal_sessions SET last_seen_at = now() - interval '20 minutes' WHERE principal_id = $1`, w.teamMaintainer.ID)
		s, _ := b.openStream("")
		s.next("heartbeat", 5*time.Second)
		s.next("heartbeat", 5*time.Second)
		s.close()
		var idle float64
		if err := w.db.Admin.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM now() - last_seen_at)::float8
			FROM portal_sessions WHERE principal_id = $1`, w.teamMaintainer.ID).Scan(&idle); err != nil {
			t.Fatal(err)
		}
		if idle < 19*60 {
			t.Errorf("the stream extended the session: idle for %.0f s", idle)
		}
	})
	t.Run("cap per session", func(t *testing.T) {
		b := w.browser(url, w.dataCascade)
		s1, _ := b.openStream("")
		s2, _ := b.openStream("")
		s1.next("agents", 5*time.Second)
		s2.next("agents", 5*time.Second)
		_, r := b.openStream("")
		if r == nil {
			t.Fatal("a third stream opened")
		}
		wantAPIError(t, "third stream", *r, http.StatusTooManyRequests, apigen.ErrorErrorRateLimited)
		// Another session of the same person is not affected.
		other := w.browser(url, w.dataCascade)
		s3, _ := other.openStream("")
		s3.next("agents", 5*time.Second)
		// Closing one frees its slot.
		s1.close()
		deadline := time.Now().Add(5 * time.Second)
		for {
			s4, r := b.openStream("")
			if s4 != nil {
				s4.next("agents", 5*time.Second)
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("slot not freed: %d %s", r.Status, r.Body)
			}
			time.Sleep(50 * time.Millisecond)
		}
	})
	t.Run("lifetime", func(t *testing.T) {
		url, _ := w.servePortalLive(portalpkg.Config{StreamLifetime: 700 * time.Millisecond})
		b := w.browser(url, w.paymentsMaint)
		s, _ := b.openStream("")
		wantEnd(t, s, apigen.EndLifetime)
		if !strings.HasPrefix(s.body(), "retry: ") {
			t.Errorf("no retry field: %q", clipBody(s.body()))
		}
	})
	t.Run("draining", func(t *testing.T) {
		b := w.browser(url, w.owner)
		s, _ := b.openStream("")
		s.next("agents", 5*time.Second)
		h.Drain()
		wantEnd(t, s, apigen.EndDraining)
		_, r := b.openStream("")
		if r == nil {
			t.Fatal("a stream opened while draining")
		}
		wantAPIError(t, "stream while draining", *r, http.StatusServiceUnavailable, apigen.ErrorErrorUnavailable)
	})
}
