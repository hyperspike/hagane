package portal

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/portal/apigen"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

func TestLiveStreamsCapAndSignOut(t *testing.T) {
	l := newLiveStreams()
	ctxA, cancelA := context.WithCancelCause(context.Background())
	ctxB, cancelB := context.WithCancelCause(context.Background())
	a, ok := l.add("s1", 2, cancelA)
	if !ok {
		t.Fatal("first stream refused")
	}
	if _, ok := l.add("s1", 2, cancelB); !ok {
		t.Fatal("second stream refused")
	}
	if _, ok := l.add("s1", 2, func(error) {}); ok {
		t.Fatal("third stream admitted over the cap")
	}
	if _, ok := l.add("s2", 2, func(error) {}); !ok {
		t.Fatal("another session is capped by s1")
	}
	l.remove("s1", a)
	if n := l.count("s1"); n != 1 {
		t.Fatalf("count after remove: %d", n)
	}
	l.endSession("s1")
	if !errors.Is(context.Cause(ctxB), errSessionEnded) {
		t.Errorf("sign-out cause: %v", context.Cause(ctxB))
	}
	if ctxA.Err() != nil {
		t.Error("a removed stream was cancelled at sign-out")
	}
	if n := l.count("s2"); n != 1 {
		t.Errorf("sign-out of s1 touched s2: %d", n)
	}
}

func TestActivityEventFormat(t *testing.T) {
	rec := httptest.NewRecorder()
	a := &activityStream{w: rec, rc: http.NewResponseController(rec)}
	d := signals.Delivery{SignalID: uuid.New(), Seq: 42, Scope: "acme/x", AgentID: uuid.New(), Agent: "@dan/laptop-0011aabb",
		ToKind: "agent", From: signals.Sender{Name: "Line\nbreak", Person: "@eve"}, DeliveredAt: time.Unix(0, 0)}
	if err := a.event("delivery", "42", deliveryView(d)); err != nil {
		t.Fatal(err)
	}
	if err := a.end(apigen.EndLifetime); err != nil {
		t.Fatal(err)
	}
	got := rec.Body.String()
	want := "event: delivery\nid: 42\ndata: {"
	if len(got) < len(want) || got[:len(want)] != want {
		t.Fatalf("event: %q", got)
	}
	// A newline in a name stays escaped inside the one data line.
	lines := 0
	for _, c := range got {
		if c == '\n' {
			lines++
		}
	}
	if lines != 7 {
		t.Errorf("%d lines, want 7 (event, id, data and a blank line; then event, data and a blank line): %q", lines, got)
	}
	if !rec.Flushed {
		t.Error("events were not flushed")
	}
}
