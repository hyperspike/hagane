package maintenance

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Change is what the operator asks for.
type Change struct {
	Mode   Mode
	Reason string
	// Drain is how long draining lasts before the cell is read-only: zero
	// goes to read-only at once. Only for Draining.
	Drain time.Duration
	// Until is when writes should be back, shown to people; zero says
	// nothing.
	Until time.Time
	By    string // who: the operator's name, or the tool's
}

// Status is the row, as the operator's status shows it.
type Status struct {
	Mode       Mode
	Reason     string
	StartedBy  string
	StartedAt  time.Time
	DrainUntil time.Time
	Until      time.Time
}

// Read reads the row as the schema owner.
func Read(ctx context.Context, pool *pgxpool.Pool) (Status, error) {
	var st Status
	var mode string
	var started, drain, until *time.Time
	err := pool.QueryRow(ctx, `SELECT mode, reason, started_by, started_at, drain_until, until FROM maintenance`).
		Scan(&mode, &st.Reason, &st.StartedBy, &started, &drain, &until)
	if err != nil {
		return st, err
	}
	st.Mode, err = ParseMode(mode)
	st.StartedAt, st.DrainUntil, st.Until = deref(started), deref(drain), deref(until)
	return st, err
}

// Effective is the mode the row puts processes in at now.
func (st Status) Effective(now time.Time) Mode {
	return row{mode: st.Mode, drainUntil: st.DrainUntil}.effective(now).Mode
}

// Set sets the row as the schema owner, and records it in every
// enterprise's audit log: system.maintenance.started when the cell leaves
// off, system.maintenance.changed while it's in maintenance, and
// system.maintenance.ended when it's off again. Every process follows
// within Poll, most within a moment (NOTIFY hagane_maintenance).
//
// The record of the start is written before the row stops writes, in the
// same transaction; that of the end after it allows them again.
func Set(ctx context.Context, pool *pgxpool.Pool, c Change, now time.Time) (Status, error) {
	c.Reason = strings.TrimSpace(c.Reason)
	switch {
	case c.Mode != Off && c.Reason == "":
		return Status{}, errors.New("maintenance: say why (--reason)")
	case len(c.Reason) > 500:
		return Status{}, errors.New("maintenance: the reason is over 500 characters")
	case c.Mode != Draining && c.Drain != 0:
		return Status{}, errors.New("maintenance: only draining has a drain")
	case c.Drain < 0, !c.Until.IsZero() && !c.Until.After(now):
		return Status{}, errors.New("maintenance: the drain and until must be in the future")
	}
	mode := c.Mode
	if mode == Draining && c.Drain == 0 {
		mode = ReadOnly
	}
	var was Status
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var m string
		var started, drain, until *time.Time
		if err := tx.QueryRow(ctx, `SELECT mode, reason, started_by, started_at, drain_until, until FROM maintenance FOR UPDATE`).
			Scan(&m, &was.Reason, &was.StartedBy, &started, &drain, &until); err != nil {
			return err
		}
		var err error
		if was.Mode, err = ParseMode(m); err != nil {
			return err
		}
		was.StartedAt, was.DrainUntil, was.Until = deref(started), deref(drain), deref(until)
		event := "system.maintenance.changed"
		switch {
		case was.Mode == Off && mode == Off:
			return nil // nothing to record
		case was.Mode == Off:
			event = "system.maintenance.started"
		case mode == Off:
			event = "system.maintenance.ended"
		}
		var drainUntil, untilAt *time.Time
		if mode == Draining {
			d := now.Add(c.Drain)
			drainUntil = &d
		}
		if !c.Until.IsZero() {
			untilAt = &c.Until
		}
		startedAt := &now
		switch {
		case mode == Off:
			startedAt = nil
		case was.Mode != Off:
			startedAt = &was.StartedAt // the same window
		}
		detail, err := json.Marshal(map[string]any{
			"mode": mode.String(), "was": was.Mode.String(), "reason": c.Reason, "by": c.By,
			"drain_until": drainUntil, "until": untilAt, "started_at": startedAt,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO audit_log (enterprise_id, at, event, operation, actor_kind, resource, detail)
			SELECT id, $1, $2, 'cli', 'operator', 'system:maintenance', $3 FROM enterprises`, now, event, detail); err != nil {
			return err
		}
		reason, by := c.Reason, c.By
		if mode == Off {
			reason, by = "", ""
		}
		_, err = tx.Exec(ctx, `UPDATE maintenance SET mode = $1, reason = $2, started_by = $3, started_at = $4,
			drain_until = $5, until = $6, updated_at = $7`, mode.column(), reason, by, startedAt, drainUntil, untilAt, now)
		return err
	})
	if err != nil {
		return Status{}, err
	}
	return Read(ctx, pool)
}
