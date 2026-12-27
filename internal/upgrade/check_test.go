package upgrade

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/store"
)

var now = time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

// healthy is a cell with nothing to stop an online upgrade from 0.41 to
// 0.42.
func healthy() Facts {
	return Facts{
		Release: "0.42.0", UpgradesFrom: "0.41.0", Now: now,
		Processes: []store.Process{{Kind: "serve", Host: "api-0", Release: "0.41.0", Schema: 240},
			{Kind: "serve", Host: "api-1", Release: "0.41.0", Schema: 240}},
		Databases: []Database{{Name: "hagane", Configured: true, Applied: 240, Built: 241, Postgres: 180001, CanMigrate: true,
			Pending: []store.Migration{{Version: 241, Name: "00241_x.sql"}}}, {Name: "signals"}},
		Backups: Backups{Configured: true, Restorable: true, RestorableAge: time.Minute, NewestCut: now.Add(-5 * time.Minute)},
		Env:     []string{"HAGANE_DATABASE_URL", "HAGANE_MIGRATE_DATABASE_URL"},
	}
}

func result(t *testing.T, r Report, check string) Result {
	t.Helper()
	for _, x := range r.Results {
		if x.Check == check {
			return x
		}
	}
	t.Fatalf("no %q check in %+v", check, r.Results)
	return Result{}
}

func TestHealthyIsOnline(t *testing.T) {
	t.Parallel()
	r := Check(healthy(), This)
	if r.Plan != Online || r.Plan.ExitCode() != 0 {
		t.Fatalf("plan %s: %+v", r.Plan, r.Results)
	}
	for _, x := range r.Results {
		if x.Status == Block {
			t.Errorf("%s blocks: %s", x.Check, x.Detail)
		}
	}
	if !slices.Contains(r.Steps, "hagane migrate") || slices.ContainsFunc(r.Steps, func(s string) bool { return strings.Contains(s, "maintenance") }) {
		t.Errorf("steps %v", r.Steps)
	}
}

func TestVersionPath(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		releases []string
		want     Status
	}{
		{"the release before", []string{"0.41.0"}, Pass},
		{"mid-roll", []string{"0.41.0", "0.42.0"}, Pass},
		{"too old", []string{"0.40.3"}, Block},
		{"newer", []string{"0.43.0"}, Block},
		{"three releases", []string{"0.41.0", "0.41.1", "0.42.0"}, Warn},
		{"a dev build running", []string{"dev"}, Warn},
	} {
		f := healthy()
		f.Processes = nil
		for _, r := range c.releases {
			f.Processes = append(f.Processes, store.Process{Release: r, Schema: 240})
		}
		if got := result(t, Check(f, This), "version path"); got.Status != c.want {
			t.Errorf("%s: %s (%s), want %s", c.name, got.Status, got.Detail, c.want)
		}
	}
	f := healthy()
	f.Release = "dev"
	if got := result(t, Check(f, This), "version path"); got.Status != Warn {
		t.Errorf("a dev build checking: %s", got.Status)
	}
}

func TestSchemaPlans(t *testing.T) {
	t.Parallel()
	// An offline migration makes it maintenance, and the steps drain.
	f := healthy()
	f.Databases[0].Pending = []store.Migration{{Version: 241, Name: "00241_big.sql", Offline: true, Rewrites: []string{"issues"}}}
	f.Databases[0].TableBytes = map[string]int64{"issues": 3 << 30}
	r := Check(f, This)
	if r.Plan != Maintenance || r.Plan.ExitCode() != 10 {
		t.Fatalf("offline: %s", r.Plan)
	}
	if s := result(t, r, "schema: hagane"); s.Status != Warn || !strings.Contains(strings.Join(s.Items, ";"), "rewrites issues (3.0 GiB)") {
		t.Errorf("offline: %+v", s)
	}
	if r.Steps[0] != `hagane maintenance on --drain 10m --reason "upgrade to 0.42.0" --wait` || r.Steps[len(r.Steps)-1] != "hagane maintenance off" {
		t.Errorf("steps %v", r.Steps)
	}
	// ...unless the cell is in a window already, for something else.
	f.Maintenance = maintenance.State{Mode: maintenance.ReadOnly, Reason: "pg upgrade"}
	if r := Check(f, This); r.Plan != Blocked || result(t, r, "maintenance").Status != Block {
		t.Errorf("offline during another window: %s", r.Plan)
	}

	// A contract migration breaks processes still on an older schema.
	f = healthy()
	f.Databases[0].Pending = []store.Migration{{Version: 241, Name: "00241_drop.sql", Contract: true}}
	if r := Check(f, This); r.Plan != Blocked || result(t, r, "schema: hagane").Status != Block {
		t.Errorf("contract with old processes: %s", r.Plan)
	}
	for i := range f.Processes {
		f.Processes[i].Schema = 241
	}
	if r := Check(f, This); r.Plan != Online {
		t.Errorf("contract once every process has its expand: %s %+v", r.Plan, result(t, r, "schema: hagane"))
	}

	// A binary older than the schema.
	f = healthy()
	f.Databases[0].Applied, f.Databases[0].Pending = 250, nil
	if r := Check(f, This); r.Plan != Blocked {
		t.Errorf("an older binary: %s", r.Plan)
	}
	f = healthy()
	f.Databases[0].Err = errors.New("connection refused")
	if r := Check(f, This); r.Plan != Blocked {
		t.Errorf("an unreadable database: %s", r.Plan)
	}
}

func TestPostgres(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.Databases[0].Postgres = 140010
	if got := result(t, Check(f, This), "postgres: hagane"); got.Status != Block || !strings.Contains(got.Detail, "14.10") {
		t.Errorf("Postgres 14: %+v", got)
	}
	f = healthy()
	f.Databases[0].Missing = []string{"pg_trgm"}
	if got := result(t, Check(f, This), "postgres: hagane"); got.Status != Block {
		t.Errorf("no pg_trgm: %+v", got)
	}
	f = healthy()
	f.Databases[0].LongTransactions = []string{"pid 7 (psql): idle in transaction for 5m0s"}
	f.Databases[0].StandbyLag = 30 * time.Second
	if got := result(t, Check(f, This), "postgres: hagane"); got.Status != Warn || !strings.Contains(got.Detail, "30s behind") {
		t.Errorf("long transactions and lag: %+v", got)
	}
}

// TestGitdb: GetVersion's answer against the release's oldest gitdb schema.
func TestGitdb(t *testing.T) {
	t.Parallel()
	ok := Gitdb{Version: "v1.4.0", Schema: 46, BinarySchema: 46, MinBinary: 44}
	for _, c := range []struct {
		g    Gitdb
		want Status
		in   string
	}{
		{ok, Pass, "v1.4.0, schema 46"},
		{Gitdb{TooOld: true}, Block, "predates GetVersion"},
		{Gitdb{Err: errors.New("connection refused")}, Block, "connection refused"},
		{Gitdb{Version: "v1.3.0", Schema: 45, BinarySchema: 45}, Block, "needs 46"},
		{Gitdb{Version: "v1.4.0", Schema: 47, BinarySchema: 46}, Warn, "rollout is unfinished"},
		{Gitdb{Version: "v1.4.0", Schema: 46, BinarySchema: 46, ReadOnly: true, Source: "gitdb-admin", Reason: "disk"}, Warn, "gitdb-admin: disk"},
		{Gitdb{Version: "v1.4.0", Schema: 46, BinarySchema: 46, ReadOnly: true, Source: "hagane"}, Pass, "schema 46"},
	} {
		f := healthy()
		f.GitdbConfigured, f.Gitdb = true, c.g
		if got := result(t, Check(f, This), "gitdb"); got.Status != c.want || !strings.Contains(got.Detail, c.in) {
			t.Errorf("%+v: %+v, want %s with %q", c.g, got, c.want, c.in)
		}
	}
	if got := result(t, Check(healthy(), This), "gitdb"); got.Status != Pass {
		t.Errorf("no gitdb: %+v", got)
	}
}

func TestBackups(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.Backups = Backups{}
	if r := Check(f, This); r.Plan != Blocked || result(t, r, "backups").Status != Block {
		t.Errorf("no backups: %s", r.Plan)
	}
	f.AllowNoBackup = true
	if r := Check(f, This); r.Plan != Online || result(t, r, "backups").Status != Warn {
		t.Errorf("no backups, allowed: %s", r.Plan)
	}
	f = healthy()
	f.Backups.RestorableAge = 2 * time.Hour
	if got := result(t, Check(f, This), "backups"); got.Status != Block {
		t.Errorf("two hours behind: %+v", got)
	}
	f = healthy()
	f.Backups.NewestCut = now.Add(-time.Hour)
	if got := result(t, Check(f, This), "backups"); got.Status != Warn {
		t.Errorf("an old cut: %+v", got)
	}
	f = healthy()
	f.Restore = errors.New("restored and not reconciled")
	if got := result(t, Check(f, This), "restore"); got.Status != Block {
		t.Errorf("restore gate: %+v", got)
	}
}

func TestConfigAndServices(t *testing.T) {
	t.Parallel()
	f := healthy()
	f.Env = []string{"HAGANE_DATABASE_URL"}
	if got := result(t, Check(f, This), "config"); got.Status != Block || !strings.Contains(got.Detail, "HAGANE_MIGRATE_DATABASE_URL") {
		t.Errorf("missing: %+v", got)
	}
	f = healthy()
	f.Env = append(f.Env, "HAGANE_VALKEY_URL", "HAGANE_BACKUP_BASE_HAGANE_URL", "HAGANE_TEST_X", "HAGANE_FROBNICATE")
	if got := result(t, Check(f, This), "config"); got.Status != Warn || got.Detail != "not read by this release: HAGANE_FROBNICATE" {
		t.Errorf("unknown: %+v", got)
	}
	c := This
	c.Renamed = map[string]string{"HAGANE_OLD": "HAGANE_NEW"}
	f = healthy()
	f.Env = append(f.Env, "HAGANE_OLD")
	if got := result(t, Check(f, c), "config"); got.Status != Warn || !strings.Contains(got.Detail, "HAGANE_OLD is now HAGANE_NEW") {
		t.Errorf("renamed: %+v", got)
	}
	f = healthy()
	f.Services = []Service{{Name: "valkey", Required: true, Err: errors.New("refused")}, {Name: "cache", Err: errors.New("refused")}}
	if got := result(t, Check(f, This), "services"); got.Status != Block {
		t.Errorf("valkey down: %+v", got)
	}
	f.Services = f.Services[1:]
	if got := result(t, Check(f, This), "services"); got.Status != Warn {
		t.Errorf("the cache down: %+v", got)
	}
	f = healthy()
	f.InFlight = map[string]int{"imports": 2}
	if got := result(t, Check(f, This), "work in flight"); got.Status != Warn {
		t.Errorf("imports: %+v", got)
	}
}

// TestKnownEnv: This.KnownEnv is every HAGANE_ variable the source names,
// so the config check doesn't call one of them unknown.
func TestKnownEnv(t *testing.T) {
	t.Parallel()
	lit := regexp.MustCompile(`"(HAGANE_[A-Z0-9_]+)"`)
	found := map[string]bool{}
	for _, dir := range []string{"../../cmd", "../../internal"} {
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			for _, m := range lit.FindAllStringSubmatch(string(b), -1) {
				if !strings.HasPrefix(m[1], "HAGANE_TEST_") {
					found[m[1]] = true
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for n := range found {
		if !slices.Contains(This.KnownEnv, n) {
			t.Errorf("%s is read and not in upgrade.This.KnownEnv", n)
		}
	}
	for _, n := range This.KnownEnv {
		if !found[n] {
			t.Errorf("%s is in upgrade.This.KnownEnv and read nowhere", n)
		}
	}
}
