package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/store/pgtest"
	"github.com/hyperspike/hagane/internal/upgrade"
)

func TestMain(m *testing.M) {
	code := m.Run()
	pgtest.Close()
	os.Exit(code)
}

// TestMaintenanceCommand: on, status and off, as forge-operator runs
// them; --wait with no Actions job running goes read-only at once.
func TestMaintenanceCommand(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := pgtest.Shared(t).NewDB(t)
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runMaintenance(ctx, d.Super, args, &out, time.Now); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return out.String()
	}
	if out := run("status"); !strings.Contains(out, "off") {
		t.Errorf("status: %q", out)
	}
	if err := runMaintenance(ctx, d.Super, []string{"on"}, &bytes.Buffer{}, time.Now); err == nil {
		t.Error("on with no reason: no error")
	}
	if err := runMaintenance(ctx, d.Super, []string{"on", "--reason", "x", "extra"}, &bytes.Buffer{}, time.Now); err == nil {
		t.Error("on with an extra argument: no error")
	}
	out := run("on", "--reason", "upgrade to 0.42", "--until", "30m", "--wait")
	if !strings.Contains(out, "draining") || !strings.Contains(out, "every Actions job has finished") {
		t.Errorf("on --wait: %q", out)
	}
	st, err := maintenance.Read(ctx, d.Super)
	if err != nil || st.Mode != maintenance.ReadOnly || st.Reason != "upgrade to 0.42" || st.Until.IsZero() {
		t.Fatalf("after on: %+v %v", st, err)
	}
	if out := run("status"); !strings.Contains(out, "read-only") || !strings.Contains(out, "writes back by") {
		t.Errorf("status: %q", out)
	}
	statusJSON := func(g func() (server.GitdbState, error)) maintenanceStatus {
		t.Helper()
		var out bytes.Buffer
		if err := maintenanceJSON(ctx, d.Super, &out, time.Now(), g); err != nil {
			t.Fatal(err)
		}
		var ms maintenanceStatus
		if err := json.Unmarshal(out.Bytes(), &ms); err != nil {
			t.Fatalf("%v: %s", err, out.String())
		}
		return ms
	}
	ms := statusJSON(func() (server.GitdbState, error) {
		return server.GitdbState{ReadOnly: true, Source: "hagane", Reason: "upgrade to 0.42"}, nil
	})
	if ms.Mode != "read-only" || ms.Reason != "upgrade to 0.42" || ms.WritesBackBy.IsZero() || ms.Gitdb == nil || !ms.Gitdb.ReadOnly || ms.Gitdb.Source != "hagane" {
		t.Errorf("status --json: %+v %+v", ms, ms.Gitdb)
	}
	if ms := statusJSON(func() (server.GitdbState, error) { return server.GitdbState{}, gitdb.ErrNoGetVersion }); ms.Gitdb == nil || ms.Gitdb.Error == "" {
		t.Errorf("status --json, old gitdb: %+v", ms.Gitdb)
	}
	run("off")
	if ms := statusJSON(nil); ms.Mode != "off" || ms.Reason != "" || ms.Gitdb != nil {
		t.Errorf("status --json, off: %+v", ms)
	}
	if st, _ := maintenance.Read(ctx, d.Super); st.Mode != maintenance.Off || st.Reason != "" {
		t.Errorf("after off: %+v", st)
	}
}

func TestMaintenanceWatcherEnv(t *testing.T) {
	for v, want := range map[string]maintenance.Mode{"": maintenance.Off, "off": maintenance.Off, "1": maintenance.ReadOnly, "on": maintenance.ReadOnly} {
		t.Setenv("HAGANE_READ_ONLY", v)
		w, err := maintenanceWatcher()
		if err != nil || w.State().Mode != want {
			t.Errorf("%q: %v %v", v, w.State().Mode, err)
		}
	}
	t.Setenv("HAGANE_READ_ONLY", "yes")
	if _, err := maintenanceWatcher(); err == nil {
		t.Error("yes: no error")
	}
}

func TestAOFWarning(t *testing.T) {
	t.Parallel()
	if w := aofWarning(map[string]string{"appendonly": "yes"}, nil); w != "" {
		t.Errorf("AOF on: %q", w)
	}
	if w := aofWarning(map[string]string{"appendonly": "no"}, nil); !strings.Contains(w, "appendonly is off") {
		t.Errorf("AOF off: %q", w)
	}
	if w := aofWarning(nil, errors.New("unknown command")); !strings.Contains(w, "couldn't read") {
		t.Errorf("CONFIG refused: %q", w)
	}
}

// TestUpgradeCommand: the check of an up-to-date cell, with no backups
// allowed, is online, as a table and as JSON; plan prints the steps.
func TestUpgradeCommand(t *testing.T) {
	d := pgtest.Shared(t).NewDB(t)
	for _, k := range []string{"HAGANE_GITDB_ADDR", "HAGANE_VALKEY_URL", "HAGANE_VALKEY_CACHE_URL", "HAGANE_BAO_ADDR",
		"HAGANE_REGISTRY_URL", "HAGANE_AUDIT_ANCHOR_BUCKET", "HAGANE_GRAPH_MIGRATE_DATABASE_URL"} {
		t.Setenv(k, "")
	}
	t.Setenv("HAGANE_SIGNALS", "off")
	t.Setenv("HAGANE_MIGRATE_DATABASE_URL", d.DSN(""))
	t.Setenv("HAGANE_DATABASE_URL", d.DSN("hagane_app"))
	ctx := context.Background()
	var out bytes.Buffer
	if err := upgradeCmd(ctx, []string{"check", "--allow-no-backup"}, &out); err != nil {
		t.Fatalf("check: %v\n%s", err, out.String())
	}
	if s := out.String(); !strings.Contains(s, "Plan: online") || !strings.Contains(s, "schema: hagane") || !strings.Contains(s, "1. hagane migrate") {
		t.Errorf("check:\n%s", s)
	}
	out.Reset()
	if err := upgradeCmd(ctx, []string{"check", "--json", "--allow-no-backup"}, &out); err != nil {
		t.Fatal(err)
	}
	var r upgrade.Report
	if err := json.Unmarshal(out.Bytes(), &r); err != nil || r.Plan != upgrade.Online || len(r.Results) == 0 {
		t.Errorf("--json: %v %+v", err, r)
	}
	// Without --allow-no-backup, a cell with no backups is blocked: exit 1.
	out.Reset()
	var code exitError
	if err := upgradeCmd(ctx, []string{"check"}, &out); !errors.As(err, &code) || code != 1 {
		t.Errorf("check with no backups: %v\n%s", err, out.String())
	}
	out.Reset()
	if err := upgradeCmd(ctx, []string{"plan"}, &out); err != nil || !strings.HasPrefix(out.String(), "1. ") {
		t.Errorf("plan: %v %q", err, out.String())
	}
	if err := upgradeCmd(ctx, []string{"frob"}, &out); err == nil {
		t.Error("an unknown subcommand")
	}
}

// TestGitdbLine: what the operator is told of gitdb's read-only.
func TestGitdbLine(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	on := func() (server.GitdbState, error) {
		return server.GitdbState{ReadOnly: true, Source: "hagane", Reason: "upgrade", Since: at}, nil
	}
	for _, c := range []struct {
		sub   string
		state func() (server.GitdbState, error)
		want  string
	}{
		{"status", on, "gitdb: read-only (hagane: upgrade) since 2026-12-27T12:00:00Z"},
		{"on", func() (server.GitdbState, error) { return server.GitdbState{}, nil }, "gitdb: writable; serve turns its read-only on"},
		{"off", on, "only what Hagane turned on"},
		{"status", func() (server.GitdbState, error) { return server.GitdbState{}, gitdb.ErrNoGetVersion }, "too old"},
		{"status", func() (server.GitdbState, error) { return server.GitdbState{}, errors.New("refused") }, "couldn't ask: refused"},
	} {
		if got := gitdbLine(c.sub, c.state); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q, want %q", c.sub, got, c.want)
		}
	}
}
