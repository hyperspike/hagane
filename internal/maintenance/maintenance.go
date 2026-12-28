// Package maintenance is the cell's maintenance mode
// (docs/design/maintenance-and-upgrades.md, part 1): what each process
// knows of it, and the operator's command that sets it.
//
// A process is in one of three modes. Off: everything as usual. Draining:
// people's and agents' writes are refused and no new work starts, while
// work already started (a running Actions job, the item a worker holds)
// finishes. Read-only: nothing writes. The mode comes from the strictest
// of three sources: the maintenance row (00244) the operator sets,
// HAGANE_READ_ONLY for the process, and the database itself when it can't
// be written (a standby, a switchover).
package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Mode is how much a process may write.
type Mode int

const (
	Off Mode = iota
	Draining
	ReadOnly
)

func (m Mode) String() string {
	switch m {
	case Draining:
		return "draining"
	case ReadOnly:
		return "read-only"
	}
	return "off"
}

// ParseMode reads a mode as the row stores it.
func ParseMode(s string) (Mode, error) {
	switch s {
	case "off":
		return Off, nil
	case "draining":
		return Draining, nil
	case "read_only", "read-only":
		return ReadOnly, nil
	}
	return Off, fmt.Errorf("maintenance: no mode %q", s)
}

func (m Mode) column() string {
	if m == ReadOnly {
		return "read_only"
	}
	return m.String()
}

// Source is where a mode came from.
type Source string

const (
	FromOperator Source = "operator"         // the maintenance row
	FromEnv      Source = "HAGANE_READ_ONLY" // the process's environment
	FromDatabase Source = "database"         // Postgres can't be written
	FromLicence  Source = "licence"          // an expired licence (AddSource)
)

// State is the mode in force, why, and until when.
type State struct {
	Mode       Mode      `json:"-"`
	Source     Source    `json:"source,omitempty"`
	Reason     string    `json:"reason,omitempty"`
	StartedAt  time.Time `json:"started_at,omitzero"`
	DrainUntil time.Time `json:"drain_until,omitzero"`
	Until      time.Time `json:"until,omitzero"` // a promise to people; it ends nothing
	// KeepDatabase is set when the only sources refusing writes leave the
	// database writable (a source added with keepDatabase): the gates
	// refuse writes, the pool's connections don't, and the writes marked
	// x-maintenance with the source's name still go through.
	KeepDatabase bool `json:"-"`
}

// Exempts says whether an operation marked x-maintenance: tag may write in
// this state: the only thing refusing writes is the source named tag. A
// window operation is a licence one too (and, where the database can't be
// written, goes through the maintenance window instead: internal/window).
//
// A lease operation (a scale set's heartbeat) writes whenever the database
// can be: draining, or kept writable. Where it can't, it is answered
// without writing (LeaseFrozen).
func (s State) Exempts(tag string) bool {
	if tag == "lease" {
		return s.Mode == Draining || s.KeepDatabase
	}
	if tag == "window" {
		tag = string(FromLicence)
	}
	return tag != "" && s.KeepDatabase && string(s.Source) == tag
}

// LeaseFrozen is whether leases can't be renewed: read-only, with the
// database not kept writable.
func (s State) LeaseFrozen() bool { return s.Mode == ReadOnly && !s.KeepDatabase }

// MarshalJSON gives the mode by name.
func (s State) MarshalJSON() ([]byte, error) {
	type plain State
	return json.Marshal(struct {
		Mode string `json:"mode"`
		plain
	}{s.Mode.String(), plain(s)})
}

// Writable is whether anything may write: the mode is off.
func (s State) Writable() bool { return s.Mode == Off }

// RetryAfter is how long a refused client should wait: until Until, or
// the drain deadline, within a minute and an hour; a minute if neither
// says.
func (s State) RetryAfter(now time.Time) time.Duration {
	at := s.Until
	if at.IsZero() && s.Mode == Draining {
		at = s.DrainUntil
	}
	d := at.Sub(now)
	return min(max(d, time.Minute), time.Hour)
}

// Message is what a refusal says.
func (s State) Message() string {
	if s.Source == FromLicence && s.Reason != "" {
		return s.Reason + " Reading, cloning and pulling go on."
	}
	m := "Hagane is in maintenance"
	switch {
	case s.Source == FromDatabase:
		m = "Hagane's database can't be written just now"
	case s.Mode == Draining:
		m = "Hagane is going into maintenance"
	}
	if s.Mode != Off {
		m += " (" + s.Mode.String() + ")"
	}
	if s.Reason != "" {
		m += ": " + s.Reason
	}
	m += ". Reading, cloning and pulling go on"
	if !s.Until.IsZero() {
		m += "; writes should be back by " + s.Until.UTC().Format(time.RFC3339)
	}
	return m + "."
}

// row is the operator's row as read.
type row struct {
	mode                         Mode
	reason                       string
	startedAt, drainUntil, until time.Time
}

// effective is the row's state at now: draining past its deadline is
// read-only.
func (r row) effective(now time.Time) State {
	s := State{Mode: r.mode, Source: FromOperator, Reason: r.reason, StartedAt: r.startedAt, DrainUntil: r.drainUntil, Until: r.until}
	if s.Mode == Draining && !s.DrainUntil.After(now) {
		s.Mode = ReadOnly
	}
	if s.Mode == Off {
		return State{}
	}
	return s
}

// strictest of two sources: the higher mode, and of two read-only ones,
// one that doesn't leave the database writable.
func strictest(a, b State) State {
	if b.Mode > a.Mode || (b.Mode == a.Mode && a.KeepDatabase && !b.KeepDatabase) {
		return b
	}
	return a
}

// SourceFunc says, at now, whether a source keeps the cell read-only, and
// why (shown to people as it is). It's asked every Poll, under the
// watcher's lock: it must be quick and must not block.
type SourceFunc func(now time.Time) (reason string, readOnly bool)

type source struct {
	name         Source
	keepDatabase bool
	f            SourceFunc
}

// Poll is how often a process re-reads the row, and asks Postgres whether
// it's in recovery: what a lost notice costs at most.
const Poll = 5 * time.Second

// dbReadOnlyFor is how long a write refused by Postgres (25006) keeps the
// process read-only before it tries to write again.
const dbReadOnlyFor = 30 * time.Second

// Watcher is a process's view of the mode. Its zero value, and a nil one,
// is always off.
type Watcher struct {
	pool *pgxpool.Pool
	env  bool
	now  func() time.Time

	mu        sync.Mutex
	row       row
	recovery  bool      // pg_is_in_recovery()
	refusedAt time.Time // the last 25006
	state     atomic.Pointer[State]
	gen       atomic.Uint64
	subs      []func(State)
	sources   []source
}

// AddSource adds a source of read-only, such as an expired licence (#16).
// With keepDatabase, it refuses writes at the gates only, leaving the
// database writable for the operations marked x-maintenance: name, for
// signing in and out, and for the workers WorkerMay lets run.
func (w *Watcher) AddSource(name Source, keepDatabase bool, f SourceFunc) {
	w.mu.Lock()
	w.sources = append(w.sources, source{name: name, keepDatabase: keepDatabase, f: f})
	w.mu.Unlock()
	w.recompute()
}

// New is a watcher for a process, readOnly being HAGANE_READ_ONLY. It is
// off (or read-only, by readOnly) until Attach gives it the pool to read
// the row from: the pool is opened with it as its gate.
func New(readOnly bool) *Watcher {
	w := &Watcher{env: readOnly, now: time.Now}
	w.state.Store(&State{})
	w.recompute()
	return w
}

// Attach reads pool's maintenance row once, so the process starts in the
// right mode; Run then follows it. A database that can't be read yet
// leaves the mode as it was, and Run tries again.
func (w *Watcher) Attach(ctx context.Context, pool *pgxpool.Pool) {
	w.pool = pool
	if err := w.refresh(ctx); err != nil {
		slog.Warn("maintenance: reading the mode", "err", err)
	}
}

// Fixed is a watcher that is always s, for tests and for commands that
// don't serve.
func Fixed(s State) *Watcher {
	w := &Watcher{now: time.Now}
	w.state.Store(&s)
	return w
}

// Pin makes a Fixed watcher s from now, as a change of mode: for tests.
func (w *Watcher) Pin(s State) {
	w.state.Store(&s)
	w.gen.Add(1)
	w.mu.Lock()
	subs := slices.Clone(w.subs)
	w.mu.Unlock()
	for _, f := range subs {
		f(s)
	}
}

// State is the mode in force.
func (w *Watcher) State() State {
	if w == nil {
		return State{}
	}
	if p := w.state.Load(); p != nil {
		return *p
	}
	return State{}
}

// ReadOnly is whether the database should be written at all, and a
// generation that changes when the answer may have: the store's pools set
// each connection's default_transaction_read_only by it.
func (w *Watcher) ReadOnly() (bool, uint64) {
	if w == nil {
		return false, 0
	}
	st := w.State()
	return st.Mode == ReadOnly && !st.KeepDatabase, w.gen.Load()
}

// OnChange calls f, in its own goroutine's order, after each change of
// mode.
func (w *Watcher) OnChange(f func(State)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.subs = append(w.subs, f)
}

// Refused tells the watcher a write failed with err: when Postgres refused
// it as read-only (25006) and the process thought it could write, the
// process is read-only for a while. It says whether err was such a
// refusal.
func (w *Watcher) Refused(err error) bool {
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "25006" {
		return false
	}
	if w == nil {
		return true
	}
	if st := w.State(); st.Mode == ReadOnly && st.Source != FromDatabase && !st.KeepDatabase {
		return true // the process made its connections read-only itself
	}
	w.mu.Lock()
	w.refusedAt = w.now()
	w.mu.Unlock()
	w.recompute()
	return true
}

// Run keeps the mode up to date until ctx ends: on NOTIFY
// hagane_maintenance, and every Poll.
func (w *Watcher) Run(ctx context.Context) {
	notices := make(chan struct{}, 1)
	go w.listen(ctx, notices)
	t := time.NewTicker(Poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-notices:
		}
		if err := w.refresh(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("maintenance: reading the mode", "err", err)
			w.recompute() // the drain deadline, and a 25006, still age
		}
	}
}

func (w *Watcher) listen(ctx context.Context, notices chan<- struct{}) {
	for ctx.Err() == nil {
		err := func() error {
			pc, err := w.pool.Acquire(ctx)
			if err != nil {
				return err
			}
			conn := pc.Hijack() // in LISTEN mode for good
			defer conn.Close(context.WithoutCancel(ctx))
			if _, err := conn.Exec(ctx, "LISTEN hagane_maintenance"); err != nil {
				return err
			}
			select { // notices may have been missed while away
			case notices <- struct{}{}:
			default:
			}
			for {
				if _, err := conn.WaitForNotification(ctx); err != nil {
					return err
				}
				select {
				case notices <- struct{}{}:
				default:
				}
			}
		}()
		if ctx.Err() != nil {
			return
		}
		slog.Warn("maintenance: lost the notification connection", "err", err)
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}

// refresh reads the row, and whether Postgres is in recovery.
func (w *Watcher) refresh(ctx context.Context) error {
	var r row
	var recovery bool
	err := pgx.BeginTxFunc(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		var mode string
		var started, drain, until *time.Time
		if err := tx.QueryRow(ctx, `SELECT m.mode, m.reason, m.started_at, m.drain_until, m.until, pg_is_in_recovery()
			FROM hagane_maintenance() m`).Scan(&mode, &r.reason, &started, &drain, &until, &recovery); err != nil {
			return err
		}
		var err error
		if r.mode, err = ParseMode(mode); err != nil {
			return err
		}
		r.startedAt, r.drainUntil, r.until = deref(started), deref(drain), deref(until)
		return nil
	})
	if err != nil {
		return err
	}
	w.mu.Lock()
	w.row, w.recovery = r, recovery
	w.mu.Unlock()
	w.recompute()
	return nil
}

func deref(t *time.Time) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.UTC()
}

// recompute works out the mode in force, and tells subscribers when it
// changed.
func (w *Watcher) recompute() {
	w.mu.Lock()
	now := w.now()
	s := w.row.effective(now)
	if w.env {
		s = strictest(s, State{Mode: ReadOnly, Source: FromEnv})
	}
	if w.recovery || (!w.refusedAt.IsZero() && now.Sub(w.refusedAt) < dbReadOnlyFor) {
		s = strictest(s, State{Mode: ReadOnly, Source: FromDatabase})
	} else {
		w.refusedAt = time.Time{}
	}
	for _, src := range w.sources {
		if reason, on := src.f(now); on {
			s = strictest(s, State{Mode: ReadOnly, Source: src.name, Reason: reason, KeepDatabase: src.keepDatabase})
		}
	}
	old := w.State()
	changed := old.Mode != s.Mode || old.Reason != s.Reason || !old.Until.Equal(s.Until) ||
		!old.DrainUntil.Equal(s.DrainUntil) || old.Source != s.Source || old.KeepDatabase != s.KeepDatabase
	if !changed {
		w.mu.Unlock()
		return
	}
	w.state.Store(&s)
	w.gen.Add(1)
	subs := append([]func(State){}, w.subs...)
	w.mu.Unlock()
	if old.Mode != s.Mode {
		slog.Info("maintenance", "mode", s.Mode.String(), "was", old.Mode.String(), "source", s.Source, "reason", s.Reason)
	}
	for _, f := range subs {
		f(s)
	}
}
