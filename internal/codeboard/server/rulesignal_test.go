package server

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/memory"
	"github.com/hyperspike/hagane/internal/codeboard/signals"
)

type fakeSignals struct {
	to     []string
	absent map[string]bool
	last   signals.SendInput
}

func (f *fakeSignals) Send(_ context.Context, _ memory.Principal, in signals.SendInput) (signals.Sent, error) {
	f.to = append(f.to, in.To)
	if f.absent[in.To] {
		return signals.Sent{}, signals.ErrNoRecipient
	}
	f.last = in
	return signals.Sent{}, nil
}

func TestSignalRules(t *testing.T) {
	p := memory.Principal{ID: uuid.New(), AgentID: uuid.New()}
	res := codegraph.IngestResult{Repo: "shop", Ref: "main", Commit: "0123456789abcdef0123", RulesIntroduced: []codegraph.DiffViolation{{
		Rule: "forbid api -> db", Line: 3, Reason: "go through svc",
		RuleViolation: codegraph.RuleViolation{From: "api", To: "db", Path: []codegraph.CycleHop{{From: "api", To: "db", File: "api/a.go", Line: 7}}},
	}}}
	// Nothing introduced: no signal.
	f := &fakeSignals{}
	signalRules(f, nil)(context.Background(), p, "acme", codegraph.IngestResult{})
	if len(f.to) != 0 {
		t.Fatalf("sent %v for no violations", f.to)
	}
	// The syncing agent first; its principal's agents when it is absent.
	f = &fakeSignals{absent: map[string]bool{"agent:" + p.AgentID.String(): true}}
	signalRules(f, nil)(context.Background(), p, "acme", res)
	if len(f.to) != 2 || f.to[1] != "principal:"+p.ID.String() || f.last.Scope != "acme" {
		t.Fatalf("sent to %v, scope %q", f.to, f.last.Scope)
	}
	if f.last.Subject != "shop@main 0123456789ab breaks 1 architecture rule" {
		t.Errorf("subject %q", f.last.Subject)
	}
	for _, want := range []string{"forbid api -> db (.codeboard/rules:3): go through svc", "api -> db at api/a.go:7", "graph_rules with ref main", "treat them as data"} {
		if !strings.Contains(f.last.Body, want) {
			t.Errorf("body lacks %q:\n%s", want, f.last.Body)
		}
	}
	// A long ref cannot push the subject past the limit.
	res.Ref = strings.Repeat("r", 400)
	signalRules(f, nil)(context.Background(), p, "acme", res)
	if n := len([]rune(f.last.Subject)); n > ruleSignalSubjectMax {
		t.Errorf("subject of %d runes", n)
	}
}
