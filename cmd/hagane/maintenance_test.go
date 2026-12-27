package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/store/pgtest"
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
	run("off")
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
