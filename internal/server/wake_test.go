package server_test

import (
	"context"
	"testing"
	"time"

	"github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/wake"
)

// TestWakeups: the writes that make work send NOTIFY hagane_wake from the
// database's triggers, and the listener wakes the pollers they're for;
// the worker's own claims, which only put work off, wake nothing.
func TestWakeups(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	alice, bob := h.as(fixture.TokenAlice), h.as(fixture.TokenBob)
	lctx, stop := context.WithCancel(ctx)
	defer stop()
	hub := wake.New()
	events, merges := hub.Subscribe(wake.Events), hub.Subscribe(wake.AutoMerge)
	go hub.Listen(lctx, h.srv.DB.App)
	for deadline := time.Now().Add(10 * time.Second); !hub.Live(); {
		if time.Now().After(deadline) {
			t.Fatal("the listener didn't connect")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// woken says whether p is woken within d; the listener's connecting
	// woke everything once, which this drains first.
	woken := func(p *wake.Poller, d time.Duration) bool {
		t.Helper()
		wctx, cancel := context.WithTimeout(ctx, d)
		defer cancel()
		return p.Wait(wctx, time.Hour)
	}
	woken(events, 500*time.Millisecond)
	woken(merges, 500*time.Millisecond)

	cr, err := bob.CreatePullWithResponse(ctx, "acme", "widgets", client.CreatePull{Title: "Add w", Head: "feature/x", Base: "main"})
	want(t, "open", cr, err, 201)
	if !woken(events, 5*time.Second) {
		t.Fatal("an event didn't wake the event pollers")
	}
	if woken(merges, 500*time.Millisecond) {
		t.Fatal("an event woke auto-merge")
	}

	rs, err := alice.CreateRepoRulesetWithResponse(ctx, "acme", "widgets", client.CreateRuleset{Name: "ci",
		Conditions: client.RulesetConditions{RefName: client.PatternCondition{Include: []string{"~DEFAULT_BRANCH"}}},
		Rules: []client.RulesetRule{{Type: client.RequiredStatusChecks, Parameters: &client.PullRequestRuleParameters{
			RequiredStatusChecks: &[]client.RequiredStatusCheck{{Context: "ci"}}}}}})
	want(t, "the ruleset", rs, err, 201)
	en, err := alice.EnablePullAutoMergeWithResponse(ctx, "acme", "widgets", 1, client.EnableAutoMerge{})
	want(t, "alice enables auto-merge", en, err, 200)
	if !woken(merges, 5*time.Second) {
		t.Fatal("enabling auto-merge didn't wake it")
	}
	// A blocked try backs off, which puts the work later: no wake-up.
	if n, err := h.srv.AutoMerges(ctx); err != nil || n != 0 {
		t.Fatalf("auto-merges: %d, %v", n, err)
	}
	if woken(merges, time.Second) {
		t.Fatal("the worker's own back-off woke auto-merge")
	}
	// A passing status nudges it.
	g, err := bob.GetPullWithResponse(ctx, "acme", "widgets", 1)
	want(t, "get", g, err, 200)
	st, err := bob.CreateCommitStatusWithResponse(ctx, "acme", "widgets", g.JSON200.Head.Sha,
		client.CreateCommitStatus{State: client.StatusSuccess, Context: ptr("ci")})
	want(t, "ci passes", st, err, 201)
	if !woken(merges, 5*time.Second) {
		t.Fatal("a passing status didn't wake auto-merge")
	}

	// A lost connection is noticed, and everything is woken when it's back.
	stop()
	for deadline := time.Now().Add(5 * time.Second); hub.Live(); {
		if time.Now().After(deadline) {
			t.Fatal("the listener stayed live after its context ended")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
