package detect

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
)

// These tests make their own signals (push), not sig's, whose sequence is
// a package variable: so they can run in parallel.

func push(id int64, class string, at time.Time, cred *uuid.UUID, detail map[string]any, repoN int) signals.Signal {
	p, o := bob, org
	return signals.Signal{ID: id, At: at, EnterpriseID: ent, OrgID: &o, RepoID: repo(repoN), Class: class, Outcome: signals.Allowed,
		PrincipalID: &p, PrincipalKind: "user", CredentialID: cred, Detail: detail}
}

func TestWorkflowFirstWrite(t *testing.T) {
	t.Parallel()
	e := New(rules("workflow-first-write"))
	env := &fakeEnv{known: map[string]bool{repo(2).String(): true}}
	wf := func(id int64, n int, path string) signals.Signal {
		// From gitdb's ref stream: no credential.
		return push(id, signals.WorkflowChanged, t0.Add(time.Duration(id)*time.Second), nil,
			map[string]any{"ref": "refs/heads/main", "path": path, "status": "added", "blob": "b1"}, n)
	}
	hs := observe(t, e, env, wf(1, 1, ".github/workflows/ci.yml"), wf(2, 1, ".github/workflows/release.yml"), wf(3, 2, ".github/workflows/ci.yml"))
	if len(hs) != 1 {
		t.Fatalf("hits %d, want 1: one for the new repo, none for the known one", len(hs))
	}
	h := hs[0]
	if h.Mode != Notify || h.PrincipalID == nil || *h.PrincipalID != bob || h.OrgID == nil || *h.OrgID != org ||
		h.Summary["value"] != repo(1).String() || h.Summary["path"] != ".github/workflows/ci.yml" || h.GroupKey != "principal:"+bob.String() {
		t.Fatalf("hit %+v", h)
	}
}

func TestWorkflowSpray(t *testing.T) {
	t.Parallel()
	e := New(rules("workflow-spray"))
	var gs []signals.Signal
	for i := range 4 {
		// Four repos with one blob, and a fifth with another: not yet.
		gs = append(gs, push(int64(i+1), signals.WorkflowChanged, t0.Add(time.Duration(i)*time.Minute), nil,
			map[string]any{"path": ".github/workflows/x.yml", "blob": "aaaa"}, i))
	}
	gs = append(gs, push(5, signals.WorkflowChanged, t0.Add(5*time.Minute), nil, map[string]any{"path": ".github/workflows/x.yml", "blob": "bbbb"}, 4))
	// A deleted workflow has no blob, and isn't counted.
	gs = append(gs, push(6, signals.WorkflowChanged, t0.Add(6*time.Minute), nil, map[string]any{"path": ".github/workflows/x.yml"}, 5))
	if hs := observe(t, e, none, gs...); len(hs) != 0 {
		t.Fatalf("hits %d", len(hs))
	}
	hs := observe(t, e, none, push(7, signals.WorkflowChanged, t0.Add(7*time.Minute), nil, map[string]any{"path": ".github/workflows/x.yml", "blob": "aaaa"}, 6))
	if len(hs) != 1 {
		t.Fatalf("the fifth repo with blob aaaa: %d hits", len(hs))
	}
	h := hs[0]
	if h.Response != FreezePrincipal || h.Count != 5 || h.GroupKey != "principal:"+bob.String()+"|blob:aaaa" || h.Summary["blob"] != "aaaa" {
		t.Fatalf("hit %+v", h)
	}
	y, err := ExportSigma(h.Rule)
	if err != nil || !strings.Contains(y, "- detail.blob") || !strings.Contains(y, "workflow.changed") {
		t.Fatalf("sigma %v:\n%s", err, y)
	}
}

func TestReleaseTagMoved(t *testing.T) {
	t.Parallel()
	e := New(rules("release-tag-moved", "release-tag-burst"))
	mv := func(id int64, reachable any) signals.Signal {
		d := map[string]any{"ref": fmt.Sprintf("refs/tags/v1.%d", id), "before": "a", "after": "b"}
		if reachable != nil {
			d["reachable"] = reachable
		}
		return push(id, signals.TagMoved, t0.Add(time.Duration(id)*time.Second), nil, d, 1)
	}
	// On the default branch, or unknown: no finding of its own.
	if hs := observe(t, e, none, mv(1, true), mv(2, nil), mv(3, true), mv(4, true)); len(hs) != 0 {
		t.Fatalf("hits %d", len(hs))
	}
	// Read back from the database, a bool is still a bool; the fifth move in
	// ten minutes is a burst too.
	hs := observe(t, e, none, mv(5, false))
	if len(hs) != 2 {
		t.Fatalf("hits %d, want release-tag-moved and release-tag-burst", len(hs))
	}
	for _, h := range hs {
		if h.Summary["ref"] != "refs/tags/v1.5" || h.Response != NotifyOnly {
			t.Fatalf("%s: %+v", h.Rule.ID, h.Summary)
		}
	}
	if hs[0].Rule.ID != "release-tag-moved" || hs[0].Summary["after"] != "b" || hs[1].Rule.ID != "release-tag-burst" || hs[1].Count != 5 {
		t.Fatalf("hits %s %+v, %s %+v", hs[0].Rule.ID, hs[0].Summary, hs[1].Rule.ID, hs[1].Summary)
	}
}

func TestLeakedTokenPush(t *testing.T) {
	t.Parallel()
	e := New(rules("leaked-token-push"))
	leaked1, leaked2 := uuid.New(), uuid.New()
	refused := func(id int64, leaked uuid.UUID) signals.Signal {
		g := push(id, signals.GitRefused, t0.Add(time.Duration(id)*time.Second), nil, map[string]any{"reason": signals.LeakedToken,
			"ref": "refs/heads/main", "path": "config.env", "line": float64(3), "token": "hguser_…abcd", "leaked_credential_id": leaked.String()}, 1)
		g.Outcome = signals.Refused
		return g
	}
	other := push(9, signals.GitRefused, t0, nil, map[string]any{"reason": "policy"}, 1)
	other.Outcome = signals.Refused
	hs := observe(t, e, none, other, refused(1, leaked1), refused(2, leaked1), refused(3, leaked2))
	if len(hs) != 2 {
		t.Fatalf("hits %d, want one a token", len(hs))
	}
	for i, want := range []uuid.UUID{leaked1, leaked2} {
		h := hs[i]
		if h.CredentialID == nil || *h.CredentialID != want || h.Response != FreezeCredential || h.Mode != Notify ||
			h.Summary["path"] != "config.env" || h.Summary["token"] != "hguser_…abcd" {
			t.Fatalf("hit %d: %+v", i, h)
		}
	}
	// Enforcing, the response freezes the token, not the pusher's.
	e = New(rules("leaked-token-push"))
	env := &fakeEnv{settings: map[string]Settings{"leaked-token-push": {Mode: Enforce}}}
	if hs := observe(t, e, env, refused(4, leaked1)); len(hs) != 1 || hs[0].Mode != Enforce || *hs[0].CredentialID != leaked1 {
		t.Fatalf("enforcing: %+v", hs)
	}
}

func TestEnumeration(t *testing.T) {
	t.Parallel()
	e := New(rules("enumeration"))
	cred := uuid.New()
	probe := func(id int64, target, code string, anon bool) signals.Signal {
		g := push(id, signals.APIRefused, t0.Add(time.Duration(id)*time.Second), &cred, map[string]any{"code": code, "target": target}, 1)
		g.Outcome, g.SourceIP = signals.Refused, "198.51.100.9"
		if anon {
			g.PrincipalID, g.CredentialID, g.PrincipalKind = nil, nil, ""
		}
		return g
	}
	var gs []signals.Signal
	for i := range 99 {
		gs = append(gs, probe(int64(i+1), fmt.Sprintf("repo:acme/r%d", i), "not_found", false))
	}
	// Again the same, and refusals of another kind, don't count.
	gs = append(gs, probe(200, "repo:acme/r0", "not_found", false), probe(201, "org:other", "rate_limited", false))
	if hs := observe(t, e, none, gs...); len(hs) != 0 {
		t.Fatalf("99 targets: %d hits", len(hs))
	}
	hs := observe(t, e, none, probe(300, "user:carol", "forbidden", false))
	if len(hs) != 1 || hs[0].Count != 100 || hs[0].CredentialID == nil || *hs[0].CredentialID != cred || hs[0].Summary["field"] != FieldTarget {
		t.Fatalf("the 100th: %+v", hs)
	}
	// Anonymous callers, by address.
	gs = nil
	for i := range 100 {
		gs = append(gs, probe(int64(400+i), fmt.Sprintf("org:o%d", i), "not_found", true))
	}
	if hs := observe(t, e, none, gs...); len(hs) != 1 || hs[0].GroupKey != "address:198.51.100.9" {
		t.Fatalf("anonymous: %+v", hs)
	}
	if _, err := ExportSigma(&e.Rules()[0]); err != nil {
		t.Fatal(err)
	}
}
