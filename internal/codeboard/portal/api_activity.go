package portal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

// Signals and agent activity (docs/decisions/web-ui.md, "Live signals and
// agent activity"). A person sees their agents and the delivery status of
// signals sent to them, never a subject or body: inboxes are private to
// the agent (docs/decisions/client-identity.md). Delivery status needs a
// signed-in browser session, because a personal access token is what all
// of a person's agents hold.
//
// The live stream is Server-Sent Events from a GET, so EventSource can open
// it with the session cookie and no CSRF token: it changes nothing. It
// reuses the signal hub: a wake-up carries nothing, and every read is the
// caller's own query in their transaction.

// streamPath is the stream's path below APIPrefix.
const streamPath = "/signals/stream"

// errSessionEnded is the cancel cause of a stream whose session ended.
var errSessionEnded = errors.New("portal session ended")

// streamAckWindow is how many of the newest deliveries a stream re-reads
// at each heartbeat to report acknowledgements.
const streamAckWindow = 50

func (s *apiServer) ListAgents(ctx context.Context, rq apigen.ListAgentsRequestObject) (apigen.ListAgentsResponseObject, error) {
	ag := s.p.o.Agents
	if ag == nil {
		return nil, apiErr(http.StatusServiceUnavailable, apigen.ErrorErrorUnavailable, "Agents are not available on this server.")
	}
	p, q := principal(ctx), rq.Params
	var (
		list []agents.Agent
		err  error
	)
	if q.Scope != "" {
		list, err = ag.ListInScope(ctx, p, q.Scope, q.IncludeIdle)
	} else {
		list, err = ag.ListOwn(ctx, p, q.IncludeRetired)
	}
	if err != nil {
		return nil, err
	}
	return apigen.ListAgents200JSONResponse{Scope: q.Scope, Agents: agentInfos(p, list)}, nil
}

func agentInfos(p memory.Principal, list []agents.Agent) []apigen.AgentInfo {
	out := make([]apigen.AgentInfo, 0, len(list))
	for _, a := range list {
		ai := apigen.AgentInfo{Id: a.ID, Handle: a.Handle(), Name: a.Name, Person: a.PrincipalName, Repo: a.Repo,
			Branch: a.Branch, Ephemeral: a.Ephemeral, CreatedAt: a.CreatedAt.UTC(), LastSeenAt: a.LastSeenAt.UTC(),
			LiveSessions: a.LiveSessions, Own: a.OwnedBy(p.ID)}
		if a.RetiredAt != nil {
			ai.RetiredAt = a.RetiredAt.UTC()
		}
		out = append(out, ai)
	}
	return out
}

// requireBrowser refuses bearer callers: delivery status is for the
// person in a browser, not for a token their agents also hold.
func requireBrowser(ctx context.Context) error {
	if c := callerFrom(ctx); c.bearer || c.sess.Hash == "" {
		return apiErr(http.StatusForbidden, apigen.ErrorErrorForbidden,
			"Signal delivery status needs a signed-in browser session; bearer tokens cannot read it.")
	}
	return nil
}

func (s *apiServer) signals() (*signals.Service, error) {
	if s.p.o.Signals == nil {
		return nil, apiErr(http.StatusServiceUnavailable, apigen.ErrorErrorUnavailable, "Signals are not available on this server.")
	}
	return s.p.o.Signals, nil
}

func (s *apiServer) ListSignalDeliveries(ctx context.Context, rq apigen.ListSignalDeliveriesRequestObject) (apigen.ListSignalDeliveriesResponseObject, error) {
	if err := requireBrowser(ctx); err != nil {
		return nil, err
	}
	svc, err := s.signals()
	if err != nil {
		return nil, err
	}
	limit := rq.Params.Limit
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	list, err := svc.Deliveries(ctx, principal(ctx), signals.DeliveryQuery{Before: rq.Params.Before, Limit: limit + 1})
	if err != nil {
		return nil, err
	}
	out := apigen.ListSignalDeliveries200JSONResponse{Deliveries: make([]apigen.SignalDelivery, 0, len(list))}
	if len(list) > limit {
		list, out.More = list[:limit], true
	}
	for _, d := range list {
		out.Deliveries = append(out.Deliveries, deliveryView(d))
	}
	if rq.Params.Before <= 0 && len(list) > 0 {
		out.Cursor = list[0].Seq
	}
	return out, nil
}

func deliveryView(d signals.Delivery) apigen.SignalDelivery {
	v := apigen.SignalDelivery{SignalId: d.SignalID, Seq: d.Seq, Scope: d.Scope, AgentId: d.AgentID, Agent: d.Agent,
		ToKind: apigen.SignalDeliveryToKind(d.ToKind), ToSession: d.ToSession, DeliveredAt: d.DeliveredAt.UTC(),
		ExpiresAt: d.ExpiresAt.UTC(),
		From:      apigen.SignalSender{Person: d.From.Person, Name: d.From.Name, Agent: d.From.Agent}}
	if d.AckedAt != nil {
		v.AckedAt = d.AckedAt.UTC()
	}
	if d.From.AgentID != nil {
		v.From.AgentId = *d.From.AgentID
	}
	return v
}

func (s *apiServer) StreamActivity(ctx context.Context, rq apigen.StreamActivityRequestObject) (apigen.StreamActivityResponseObject, error) {
	if err := requireBrowser(ctx); err != nil {
		return nil, err
	}
	svc, err := s.signals()
	if err != nil {
		return nil, err
	}
	if s.p.o.Hub == nil || s.p.o.Agents == nil {
		return nil, apiErr(http.StatusServiceUnavailable, apigen.ErrorErrorUnavailable, "Live updates are not available on this server.")
	}
	after := max(rq.Params.After, 0)
	if id := strings.TrimSpace(rq.Params.LastEventID); id != "" {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil && n >= 0 {
			after = n
		}
	}
	c := callerFrom(ctx)
	sctx, cancel := context.WithCancelCause(ctx)
	slot, ok := s.p.streams.add(c.sess.Hash, s.p.cfg.MaxStreamsPerSession, cancel)
	if !ok {
		cancel(nil)
		return nil, apiErr(http.StatusTooManyRequests, apigen.ErrorErrorRateLimited,
			"Too many live views are open in this session. Close one and try again.")
	}
	sub, err := s.p.o.Hub.Subscribe()
	if err != nil {
		s.p.streams.remove(c.sess.Hash, slot)
		cancel(nil)
		return nil, apiErr(http.StatusServiceUnavailable, apigen.ErrorErrorUnavailable, "The server is restarting. Try again in a moment.")
	}
	return &activityStream{p: s.p, svc: svc, ctx: sctx, cancel: cancel, slot: slot, sub: sub, c: c, after: after}, nil
}

// activityStream writes one live stream.
type activityStream struct {
	p      *Portal
	svc    *signals.Service
	ctx    context.Context
	cancel context.CancelCauseFunc
	slot   *liveStream
	sub    *signals.Subscription
	c      caller
	after  int64

	w      http.ResponseWriter
	rc     *http.ResponseController
	acks   map[string]bool // newest deliveries' acknowledgement state
	agents []byte          // last agents event sent
}

func (a *activityStream) VisitStreamActivityResponse(w http.ResponseWriter) error {
	defer func() {
		a.sub.Close()
		a.p.streams.remove(a.c.sess.Hash, a.slot)
		a.cancel(nil)
	}()
	cfg := a.p.cfg
	a.w, a.rc = w, http.NewResponseController(w)
	// The server's write timeout is for ordinary responses; this one ends
	// by itself within the lifetime and a heartbeat.
	deadline := time.Now().Add(cfg.StreamLifetime + 2*cfg.StreamHeartbeat + 30*time.Second)
	_ = a.rc.SetWriteDeadline(deadline)
	_ = a.rc.SetReadDeadline(deadline)
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	// Tells nginx not to buffer this response even where proxy_buffering
	// is on.
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if err := a.write("retry: 5000\n\n"); err != nil {
		return nil
	}
	if err := a.start(); err != nil {
		return a.fail(err)
	}
	life := time.NewTimer(cfg.StreamLifetime)
	defer life.Stop()
	tick := time.NewTicker(cfg.StreamHeartbeat)
	defer tick.Stop()
	for {
		var err error
		select {
		case <-a.ctx.Done():
			if errors.Is(context.Cause(a.ctx), errSessionEnded) {
				_ = a.end(apigen.EndSession)
			}
			return nil
		case <-a.sub.Done:
			_ = a.end(apigen.EndDraining)
			return nil
		case <-life.C:
			_ = a.end(apigen.EndLifetime)
			return nil
		case <-a.sub.C:
			err = a.flushNew(true)
		case <-tick.C:
			err = a.heartbeat()
		}
		if err != nil {
			return a.fail(err)
		}
	}
}

// start sets the cursor (now, when the client has none), the baseline of
// acknowledgements, and sends the agents and any deliveries after the
// cursor.
func (a *activityStream) start() error {
	if a.after <= 0 {
		latest, err := a.svc.Deliveries(a.ctx, a.c.p, signals.DeliveryQuery{Limit: 1})
		if err != nil {
			return err
		}
		if len(latest) > 0 {
			a.after = latest[0].Seq
		}
	}
	recent, err := a.svc.Deliveries(a.ctx, a.c.p, signals.DeliveryQuery{Limit: streamAckWindow})
	if err != nil {
		return err
	}
	a.acks = make(map[string]bool, len(recent))
	for _, d := range recent {
		a.acks[deliveryKey(d)] = d.AckedAt != nil
	}
	if err := a.sendAgents(); err != nil {
		return err
	}
	return a.flushNew(false)
}

// flushNew sends the deliveries after the cursor. After a wake-up (check)
// the session is re-checked before anything is sent.
func (a *activityStream) flushNew(check bool) error {
	for {
		list, err := a.svc.Deliveries(a.ctx, a.c.p, signals.DeliveryQuery{After: a.after, Limit: signals.MaxDeliveryRows})
		if err != nil {
			return err
		}
		if len(list) == 0 {
			return nil
		}
		if check {
			if err := a.checkSession(); err != nil {
				return err
			}
			check = false
		}
		for _, d := range list {
			if err := a.event("delivery", strconv.FormatInt(d.Seq, 10), deliveryView(d)); err != nil {
				return err
			}
			a.after = d.Seq
			a.acks[deliveryKey(d)] = d.AckedAt != nil
		}
		if len(list) < signals.MaxDeliveryRows {
			return nil
		}
	}
}

// heartbeat re-checks the session, catches up on anything a missed
// wake-up left, reports new acknowledgements and agent changes, and sends
// the heartbeat.
func (a *activityStream) heartbeat() error {
	if err := a.checkSession(); err != nil {
		return err
	}
	if err := a.flushNew(false); err != nil {
		return err
	}
	recent, err := a.svc.Deliveries(a.ctx, a.c.p, signals.DeliveryQuery{Limit: streamAckWindow})
	if err != nil {
		return err
	}
	for _, d := range recent {
		k, acked := deliveryKey(d), d.AckedAt != nil
		if was, ok := a.acks[k]; ok && was != acked {
			// No id: the cursor stays where it is.
			if err := a.event("delivery", "", deliveryView(d)); err != nil {
				return err
			}
		}
		a.acks[k] = acked
	}
	if len(a.acks) > 4*streamAckWindow {
		a.acks = make(map[string]bool, len(recent))
		for _, d := range recent {
			a.acks[deliveryKey(d)] = d.AckedAt != nil
		}
	}
	if err := a.sendAgents(); err != nil {
		return err
	}
	return a.event("heartbeat", "", apigen.StreamHeartbeat{At: time.Now().UTC().Truncate(time.Second)})
}

// checkSession ends the stream once its session has ended (sign-out on
// another replica, idle or absolute timeout) or its principal is disabled.
// It never extends the session.
func (a *activityStream) checkSession() error {
	sess, err := a.p.sess.byHash(a.ctx, a.c.sess.Hash, false)
	if errors.Is(err, ErrNoSession) {
		return errSessionEnded
	}
	if err != nil {
		return err
	}
	if _, err := a.p.o.Identities.Principal(a.ctx, sess.Principal); err != nil {
		return errSessionEnded
	}
	return nil
}

func (a *activityStream) sendAgents() error {
	list, err := a.p.o.Agents.ListOwn(a.ctx, a.c.p, false)
	if err != nil {
		return err
	}
	body, err := json.Marshal(apigen.AgentList{Agents: agentInfos(a.c.p, list)})
	if err != nil {
		return err
	}
	if bytes.Equal(body, a.agents) {
		return nil
	}
	a.agents = body
	return a.raw("agents", "", body)
}

// fail ends the stream after an error: the session ending is said so;
// anything else is logged and the client reconnects.
func (a *activityStream) fail(err error) error {
	switch {
	case errors.Is(err, errSessionEnded) || errors.Is(context.Cause(a.ctx), errSessionEnded):
		_ = a.end(apigen.EndSession)
	case errors.Is(err, errClientGone), a.ctx.Err() != nil:
	default:
		a.p.log.Warn("activity stream ended", "err", err, "request_id", memory.RequestID(a.ctx))
		_ = a.end(apigen.EndLifetime)
	}
	return nil
}

func (a *activityStream) end(reason apigen.StreamEndReason) error {
	return a.event("end", "", apigen.StreamEnd{Reason: reason})
}

// errClientGone is a failed write: the browser went away.
var errClientGone = errors.New("client gone")

func (a *activityStream) event(name, id string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return a.raw(name, id, body)
}

// raw writes one event. JSON never contains a raw newline, so the data is
// always one line.
func (a *activityStream) raw(name, id string, data []byte) error {
	var b strings.Builder
	b.WriteString("event: " + name + "\n")
	if id != "" {
		b.WriteString("id: " + id + "\n")
	}
	b.WriteString("data: ")
	b.Write(data)
	b.WriteString("\n\n")
	return a.write(b.String())
}

func (a *activityStream) write(s string) error {
	if _, err := a.w.Write([]byte(s)); err != nil {
		return errClientGone
	}
	if err := a.rc.Flush(); err != nil {
		return errClientGone
	}
	return nil
}

func deliveryKey(d signals.Delivery) string { return d.SignalID.String() + "/" + d.AgentID.String() }

// --- streams per session -------------------------------------------------

// liveStreams counts the open streams of each session on this replica, to
// cap them and to end them at sign-out.
type liveStreams struct {
	mu   sync.Mutex
	open map[string]map[*liveStream]struct{}
}

type liveStream struct {
	cancel context.CancelCauseFunc
}

func newLiveStreams() *liveStreams { return &liveStreams{open: map[string]map[*liveStream]struct{}{}} }

// add registers a stream unless the session already holds limit of them.
func (l *liveStreams) add(session string, limit int, cancel context.CancelCauseFunc) (*liveStream, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	set := l.open[session]
	if len(set) >= limit {
		return nil, false
	}
	if set == nil {
		set = map[*liveStream]struct{}{}
		l.open[session] = set
	}
	s := &liveStream{cancel: cancel}
	set[s] = struct{}{}
	return s, true
}

func (l *liveStreams) remove(session string, s *liveStream) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if set := l.open[session]; set != nil {
		delete(set, s)
		if len(set) == 0 {
			delete(l.open, session)
		}
	}
}

// endSession ends every stream of a session.
func (l *liveStreams) endSession(session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for s := range l.open[session] {
		s.cancel(errSessionEnded)
	}
}

func (l *liveStreams) count(session string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.open[session])
}
