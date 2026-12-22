package security

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/codeboard/agents"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

type recordingObserver struct {
	mu         sync.Mutex
	reattached []time.Duration
	replaced   []time.Duration
	sweeps     []agents.Stats
}

func (o *recordingObserver) AgentReattached(d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reattached = append(o.reattached, d)
}

func (o *recordingObserver) AgentReplacedRetired(d time.Duration) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.replaced = append(o.replaced, d)
}

func (o *recordingObserver) AgentSweep(_ agents.SweepResult, st agents.Stats) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sweeps = append(o.sweeps, st)
}

// TestAgentSweep: the sweep ends lapsed sessions when they lapsed, retires
// ephemeral agents without a session and agents idle for the period with
// no live session, and nothing else; retired credentials stop working and
// each retirement is audited.
func TestAgentSweep(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := agents.New(w.db.App)
	const scope = "acme/platform/payments"
	backdate := func(id uuid.UUID, ago string) {
		t.Helper()
		if _, err := w.db.Admin.Exec(ctx, "UPDATE agents SET last_seen_at = now() - $2::interval WHERE id = $1", id, ago); err != nil {
			t.Fatal(err)
		}
	}
	lapse := func(session uuid.UUID, ago string) {
		t.Helper()
		if _, err := w.db.Admin.Exec(ctx, "UPDATE agent_sessions SET last_seen_at = now() - $2::interval WHERE id = $1", session, ago); err != nil {
			t.Fatal(err)
		}
	}

	idle := w.register(w.paymentsWriter, "idle", scope)     // 91 days, session lapsed long ago
	busy := w.register(w.paymentsWriter, "busy", scope)     // 91 days idle on record, but a live session
	recent := w.register(w.paymentsWriter, "recent", scope) // 89 days, session lapsed
	backdate(idle.id, "91 days")
	lapse(idle.session, "91 days")
	backdate(busy.id, "91 days")
	backdate(recent.id, "89 days")
	lapse(recent.session, "89 days")
	eph, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Name: "job", Ephemeral: true})
	if err != nil {
		t.Fatal(err)
	}
	lapse(eph.SessionID, "10 minutes") // its client was killed
	// created_at is fixed by the guard trigger; skip triggers for this one
	// fixture update.
	if err := pgx.BeginFunc(ctx, w.db.Admin, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL session_replication_role = replica"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "UPDATE agents SET created_at = now() - interval '10 minutes' WHERE id = $1", eph.Agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	res, _, err := svc.Sweep(ctx, agents.DefaultRetireAfter)
	if err != nil {
		t.Fatal(err)
	}
	if res.Skipped || res.IdleRetired != 1 || res.EphemeralRetired != 1 || res.SessionsEnded != 3 {
		t.Fatalf("sweep: %+v, want 3 sessions ended, 1 idle and 1 ephemeral retired", res)
	}
	retired := func(id uuid.UUID) bool {
		var r bool
		if err := w.db.Admin.QueryRow(ctx, "SELECT retired_at IS NOT NULL FROM agents WHERE id = $1", id).Scan(&r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	for name, c := range map[string]struct {
		id   uuid.UUID
		want bool
	}{"idle": {idle.id, true}, "busy": {busy.id, false}, "recent": {recent.id, false}, "ephemeral": {eph.Agent.ID, true}} {
		if got := retired(c.id); got != c.want {
			t.Errorf("%s agent retired = %v, want %v", name, got, c.want)
		}
	}
	var endedAt, lastSeen time.Time
	if err := w.db.Admin.QueryRow(ctx, "SELECT ended_at, last_seen_at FROM agent_sessions WHERE id = $1", recent.session).Scan(&endedAt, &lastSeen); err != nil {
		t.Fatal(err)
	}
	if endedAt.Sub(lastSeen) != agents.SessionTTL {
		t.Errorf("lapsed session ended %v after it was last seen, want when it lapsed (%v)", endedAt.Sub(lastSeen), agents.SessionTTL)
	}
	if _, _, err := svc.Authenticate(ctx, w.paymentsWriter, idle.token, uuid.Nil); reasonOf(err) != agents.ReasonRetired {
		t.Errorf("retired agent's credential: %v", err)
	}
	var audits int
	if err := w.db.Admin.QueryRow(ctx, "SELECT count(*) FROM audit_events WHERE action = 'agent.retired' AND actor_id IS NULL").Scan(&audits); err != nil || audits != 2 {
		t.Errorf("retirement audit rows: %d, %v", audits, err)
	}
	// A second sweep has nothing left to do.
	if res, _, err := svc.Sweep(ctx, agents.DefaultRetireAfter); err != nil || res.IdleRetired+res.EphemeralRetired+res.SessionsEnded != 0 {
		t.Errorf("second sweep: %+v, %v", res, err)
	}
}

// TestAgentSweepBounds: the period cannot be set below 7 days, from Go or
// raw SQL as the app role, and concurrent sweeps do not overlap.
func TestAgentSweepBounds(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	svc := agents.New(w.db.App)
	a := w.register(w.paymentsWriter, "laptop", "acme/platform/payments")
	backdate := "UPDATE agents SET last_seen_at = now() - interval '6 days' WHERE id = $1"
	if _, err := w.db.Admin.Exec(ctx, backdate, a.id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE agent_sessions SET ended_at = now() WHERE id = $1", a.session); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Sweep(ctx, 24*time.Hour); err == nil {
		t.Error("a one-day period was accepted")
	}
	for _, period := range []string{"1 day", "0 seconds", "-90 days"} {
		if err := w.asApp(w.paymentsWriter, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "SELECT cb_sweep_agents($1::interval)", period)
			return err
		}); err == nil {
			t.Errorf("cb_sweep_agents(%s) as the app role succeeded", period)
		}
	}
	if err := w.asApp(w.paymentsWriter, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "SELECT cb_sweep_agents(NULL)")
		return err
	}); err == nil {
		t.Error("cb_sweep_agents(NULL) succeeded")
	}
	var retired bool
	_ = w.db.Admin.QueryRow(ctx, "SELECT retired_at IS NOT NULL FROM agents WHERE id = $1", a.id).Scan(&retired)
	if retired {
		t.Fatal("a 6-day idle agent was retired")
	}

	// Hold the sweep lock: a concurrent sweep skips.
	tx, err := w.db.Admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtext('cb_sweep_agents'))"); err != nil {
		t.Fatal(err)
	}
	if res, _, err := svc.Sweep(ctx, agents.DefaultRetireAfter); err != nil || !res.Skipped {
		t.Errorf("concurrent sweep: %+v, %v", res, err)
	}
}

// TestAgentRetirementMeasurements: the measurements the 90-day period is
// reviewed with are recorded.
func TestAgentRetirementMeasurements(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	obs := &recordingObserver{}
	svc := agents.New(w.db.App)
	svc.Observer = obs
	const scope = "acme/platform/payments"
	a := w.register(w.paymentsWriter, "laptop", scope)
	maint := w.register(w.paymentsMaint, "maint", scope)

	// Re-attaching after 10 idle days.
	if _, err := w.db.Admin.Exec(ctx, "UPDATE agents SET last_seen_at = now() - interval '10 days' WHERE id = $1", a.id); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Credential: a.token}); err != nil {
		t.Fatal(err)
	}
	if len(obs.reattached) != 1 || obs.reattached[0] < 10*24*time.Hour || obs.reattached[0] > 10*24*time.Hour+time.Minute {
		t.Errorf("re-attach idle: %v", obs.reattached)
	}

	// Unacknowledged signals waiting on an agent idle for 8 days.
	if _, err := signals.New(w.db.App).Send(ctx, w.as(w.paymentsMaint, maint), signals.SendInput{Scope: scope, To: a.handle, Subject: "waiting"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Admin.Exec(ctx, "UPDATE agents SET last_seen_at = now() - interval '8 days' WHERE id = $1", a.id); err != nil {
		t.Fatal(err)
	}
	_, st, err := svc.Sweep(ctx, agents.DefaultRetireAfter)
	if err != nil {
		t.Fatal(err)
	}
	if st.LiveAgents != 2 || st.Idle7d != 1 || st.Idle30d != 0 || st.Waiting7d != 1 || st.Waiting30d != 0 || len(obs.sweeps) != 1 {
		t.Errorf("stats: %+v (sweeps observed: %d)", st, len(obs.sweeps))
	}

	// A new agent taking a retired agent's name: the worktree came back.
	if err := svc.Retire(ctx, w.paymentsWriter, a.id); err != nil {
		t.Fatal(err)
	}
	reg, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Name: "laptop"})
	if err != nil || reg.Agent.Name != "laptop" {
		t.Fatalf("replacement: %+v, %v", reg, err)
	}
	if len(obs.replaced) != 1 {
		t.Errorf("replaced-retired observations: %v", obs.replaced)
	}
	// A name never retired records nothing.
	if _, err := svc.Register(ctx, w.paymentsWriter, agents.RegisterInput{Name: "fresh"}); err != nil {
		t.Fatal(err)
	}
	if len(obs.replaced) != 1 {
		t.Errorf("a fresh name was counted as a replacement: %v", obs.replaced)
	}
}
