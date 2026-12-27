package window_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/window"
	"github.com/hyperspike/hagane/internal/window/windowtest"
)

type flushed struct {
	sessions map[uuid.UUID]time.Time // → revoked at
	revoked  map[uuid.UUID]time.Time
	records  []string
	failAt   int // fail the nth record (1-based), once
}

func (f *flushed) Session(_ context.Context, s window.Session, revoked time.Time) error {
	f.sessions[s.ID] = revoked
	return nil
}

func (f *flushed) Revoke(_ context.Context, id uuid.UUID, at time.Time) error {
	f.revoked[id] = at
	return nil
}

func (f *flushed) Audit(_ context.Context, r window.Record) error {
	if f.failAt == len(f.records)+1 {
		f.failAt = 0
		return errors.New("postgres went away")
	}
	f.records = append(f.records, string(r.Body))
	return nil
}

func TestWindow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w, _ := windowtest.Start(t)
	now := time.Now().UTC().Truncate(time.Microsecond)

	// A sign-in begun is taken once.
	state := []byte("state-hash")
	if err := w.BeginLogin(ctx, state, window.Login{ProviderID: uuid.New(), Nonce: "n"}); err != nil {
		t.Fatal(err)
	}
	if l, ok, err := w.TakeLogin(ctx, state); err != nil || !ok || l.Nonce != "n" {
		t.Fatalf("take: %+v %v %v", l, ok, err)
	}
	if _, ok, _ := w.TakeLogin(ctx, state); ok {
		t.Error("a sign-in begun taken twice")
	}
	// An assertion is seen once.
	if fresh, err := w.Once(ctx, "a", now.Add(time.Minute)); err != nil || !fresh {
		t.Fatalf("once: %v %v", fresh, err)
	}
	if fresh, _ := w.Once(ctx, "a", now.Add(time.Minute)); fresh {
		t.Error("an assertion consumed twice")
	}

	if w.Pending() {
		t.Fatal("pending before anything was kept")
	}
	s := window.Session{ID: uuid.New(), PrincipalID: uuid.New(), SecretHash: []byte("secret"), CreatedAt: now,
		ExpiresAt: now.Add(time.Hour), IdleTimeout: 10 * time.Minute, LastUsedAt: now}
	if err := w.PutSession(ctx, s); err != nil {
		t.Fatal(err)
	}
	if !w.Pending() {
		t.Error("not pending after a session")
	}
	if got, ok, err := w.Session(ctx, []byte("secret"), now.Add(5*time.Minute)); err != nil || !ok || got.ID != s.ID {
		t.Fatalf("session: %+v %v %v", got, ok, err)
	}
	if _, ok, _ := w.Session(ctx, []byte("secret"), now.Add(11*time.Minute)); ok {
		t.Error("an idle session is live")
	}
	if err := w.Touch(ctx, s, now.Add(9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := w.Session(ctx, []byte("secret"), now.Add(11*time.Minute)); !ok {
		t.Error("a touched session went idle")
	}
	if _, ok, _ := w.Session(ctx, []byte("other"), now); ok {
		t.Error("an unknown secret is a session")
	}

	old := uuid.New()
	for _, id := range []uuid.UUID{s.ID, old} {
		if err := w.Deny(ctx, id, now); err != nil {
			t.Fatal(err)
		}
	}
	if d, err := w.Denied(ctx, old); err != nil || !d {
		t.Errorf("denied: %v %v", d, err)
	}
	if d, _ := w.Denied(ctx, uuid.New()); d {
		t.Error("an id never denied is")
	}
	for _, ev := range []string{"one", "two", "three"} {
		if err := w.Audit(ctx, window.AuditAPI, ev); err != nil {
			t.Fatal(err)
		}
	}

	// A flush cut off part way is resumed, records in order, none twice.
	f := &flushed{sessions: map[uuid.UUID]time.Time{}, revoked: map[uuid.UUID]time.Time{}, failAt: 2}
	if _, _, _, err := w.Flush(ctx, f); err == nil {
		t.Fatal("a failing flush succeeded")
	}
	if !w.Pending() {
		t.Error("not pending after a cut-off flush")
	}
	n, d, a, err := w.Flush(ctx, f)
	if err != nil || n != 0 || d != 0 || a != 2 {
		t.Fatalf("second flush: %d %d %d %v", n, d, a, err)
	}
	if got := f.records; len(got) != 3 || got[0] != `"one"` || got[2] != `"three"` {
		t.Errorf("records %v", got)
	}
	if !f.sessions[s.ID].Equal(now) {
		t.Errorf("the session signed out during the window is written revoked at %v", f.sessions[s.ID])
	}
	if !f.revoked[old].Equal(now) || len(f.revoked) != 2 {
		t.Errorf("revoked %v", f.revoked)
	}
	if w.Pending() {
		t.Error("pending after the flush")
	}
	if _, ok, _ := w.Session(ctx, []byte("secret"), now); ok {
		t.Error("the session is still read from Valkey after the flush")
	}
	if d, _ := w.Denied(ctx, old); d {
		t.Error("the deny list outlived the flush")
	}
}
