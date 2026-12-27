// Package upgrade is the pre-flight upgrade check
// (docs/design/maintenance-and-upgrades.md, part 2): what the new
// release's binary finds of the cell it's about to run in, judged against
// the release's own Compat, ending in a plan: online, maintenance, or
// blocked. It only reads.
//
// What the cell is (Facts) is gathered by the caller, so the judging is
// the same in tests as in a cell.
package upgrade

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/store"
)

// Status is one check's outcome.
type Status string

const (
	Pass  Status = "pass"
	Warn  Status = "warn"
	Block Status = "block"
)

// Plan is how the upgrade can go.
type Plan string

const (
	// Online: migrate, then roll.
	Online Plan = "online"
	// Maintenance: drain, migrate, roll, end.
	Maintenance Plan = "maintenance"
	// Blocked: fix what blocks first.
	Blocked Plan = "blocked"
)

// ExitCode is the plan as `hagane upgrade check` exits: 0 online, 10
// maintenance, 1 blocked.
func (p Plan) ExitCode() int {
	switch p {
	case Online:
		return 0
	case Maintenance:
		return 10
	}
	return 1
}

// Result is one check.
type Result struct {
	Check  string   `json:"check"`
	Status Status   `json:"status"`
	Detail string   `json:"detail"`
	Items  []string `json:"items,omitempty"`
}

// Report is the check's answer.
type Report struct {
	Release      string   `json:"release"`
	Revision     string   `json:"revision,omitempty"`
	UpgradesFrom string   `json:"upgrades_from,omitempty"`
	Plan         Plan     `json:"plan"`
	Results      []Result `json:"results"`
	Steps        []string `json:"steps"`
}

// Database is one of the cell's databases, as found.
type Database struct {
	Name string // hagane, signals, graph
	// Configured is false for one the cell doesn't use.
	Configured bool
	Err        error
	// Applied is the newest migration applied.
	Applied int64
	// Pending are the migrations this binary would apply, oldest first.
	// Only Hagane's are annotated; the others' are taken as online.
	Pending []store.Migration
	// Built is the newest migration this binary embeds.
	Built int64
	// Postgres is the server's version (server_version_num), 0 unread.
	Postgres int
	// Missing are the extensions its migrations need that the server
	// doesn't have to install.
	Missing []string
	// CanMigrate is whether the migrator may create in it.
	CanMigrate bool
	// LongTransactions are the sessions in a transaction for more than a
	// minute, which would block DDL.
	LongTransactions []string
	// StandbyLag is the largest replay lag of its standbys.
	StandbyLag time.Duration
	// TableBytes are the sizes of the tables pending migrations rewrite.
	TableBytes map[string]int64
}

// Backups is what `hagane backup status` says.
type Backups struct {
	// Configured is false when no database archives its WAL.
	Configured bool
	Err        error
	Restorable bool
	// RestorableAge is how far behind now a restore would land.
	RestorableAge time.Duration
	// NewestCut is the newest cut's time; zero when there's none.
	NewestCut time.Time
}

// Service is something the cell talks to.
type Service struct {
	Name     string
	Required bool
	Err      error
}

// Facts are what the caller found of the cell.
type Facts struct {
	Release, Revision, UpgradesFrom string
	Processes                       []store.Process
	Databases                       []Database
	// GitdbConfigured says the cell uses gitdb; Gitdb is what its
	// GetVersion said.
	GitdbConfigured bool
	Gitdb           Gitdb
	Backups         Backups
	// AllowNoBackup makes missing backups a warning (a cell without them).
	AllowNoBackup bool
	// Restore is restore.Gate's answer: nil when nothing waits to be
	// reconciled.
	Restore error
	// Env are the cell's HAGANE_ variables, by name (values aren't kept).
	Env      []string
	Services []Service
	// InFlight counts long work running, by kind.
	InFlight    map[string]int
	Maintenance maintenance.State
	Now         time.Time
}

// Check judges f against c.
func Check(f Facts, c Compat) Report {
	r := Report{Release: f.Release, Revision: f.Revision, UpgradesFrom: f.UpgradesFrom}
	maint, why := needsMaintenance(f)
	r.Results = append(r.Results, versionPath(f))
	for _, d := range f.Databases {
		r.Results = append(r.Results, schema(f, d, maint))
	}
	for _, d := range f.Databases {
		if d.Configured && d.Err == nil {
			r.Results = append(r.Results, postgres(d, c))
		}
	}
	r.Results = append(r.Results, gitdb(f, c), backups(f), restoreGate(f), config(f, c), services(f), inFlight(f),
		maintenanceState(f, maint, why))
	r.Plan = Online
	if maint {
		r.Plan = Maintenance
	}
	for _, x := range r.Results {
		if x.Status == Block {
			r.Plan = Blocked
		}
	}
	r.Steps = steps(r.Plan, f)
	return r
}

// needsMaintenance is whether a pending migration can't run online.
func needsMaintenance(f Facts) (bool, string) {
	for _, d := range f.Databases {
		for _, m := range d.Pending {
			if m.Offline {
				return true, d.Name + " " + m.Name + " is offline"
			}
		}
	}
	return false, ""
}

// release is a release's numbers; ok false for a development build or a
// name that isn't one.
func release(s string) ([3]int, bool) {
	var v [3]int
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	if len(parts) != 3 {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.Atoi(strings.SplitN(p, "-", 2)[0])
		if err != nil || n < 0 {
			return v, false
		}
		v[i] = n
	}
	return v, true
}

func compare(a, b [3]int) int { return slices.Compare(a[:], b[:]) }

func versionPath(f Facts) Result {
	res := Result{Check: "version path", Status: Pass}
	releases := map[string]int{}
	for _, p := range f.Processes {
		releases[p.Release]++
	}
	names := make([]string, 0, len(releases))
	for n := range releases {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		res.Items = append(res.Items, fmt.Sprintf("%s: %d running", n, releases[n]))
	}
	this, ok := release(f.Release)
	if !ok {
		res.Status, res.Detail = Warn, "this is a development build ("+f.Release+"): the version path isn't checked"
		return res
	}
	from, hasFrom := release(f.UpgradesFrom)
	var old, newer, dev []string
	for _, n := range names {
		v, ok := release(n)
		switch {
		case !ok:
			dev = append(dev, n)
		case compare(v, this) > 0:
			newer = append(newer, n)
		case hasFrom && compare(v, from) < 0:
			old = append(old, n)
		}
	}
	switch {
	case len(old) > 0:
		res.Status = Block
		res.Detail = fmt.Sprintf("%s is running, older than %s, the oldest %s upgrades from: upgrade through the releases between first",
			strings.Join(old, ", "), f.UpgradesFrom, f.Release)
	case len(newer) > 0:
		res.Status = Block
		res.Detail = fmt.Sprintf("%s is running, newer than %s: going back a release isn't supported", strings.Join(newer, ", "), f.Release)
	case len(dev) > 0:
		res.Status, res.Detail = Warn, "development builds are running ("+strings.Join(dev, ", ")+"): they aren't checked"
	case len(names) > 2:
		res.Status, res.Detail = Warn, fmt.Sprintf("%d releases are running: finish the last roll first", len(names))
	case len(names) == 0:
		res.Detail = "no process has been seen in the last 5 minutes"
	default:
		res.Detail = "every running release upgrades to " + f.Release
	}
	return res
}

func schema(f Facts, d Database, maint bool) Result {
	res := Result{Check: "schema: " + d.Name, Status: Pass}
	switch {
	case !d.Configured:
		res.Detail = "not used by this cell"
		return res
	case d.Err != nil:
		res.Status, res.Detail = Block, "can't be read: "+d.Err.Error()
		return res
	case d.Applied > d.Built:
		res.Status = Block
		res.Detail = fmt.Sprintf("the database has migrations up to %05d and this binary only %05d: it's an older release than the cell's",
			d.Applied, d.Built)
		return res
	case len(d.Pending) == 0:
		res.Detail = fmt.Sprintf("up to date (%05d)", d.Applied)
		return res
	}
	var breaks []string
	for _, m := range d.Pending {
		kind := "expand"
		switch {
		case m.Offline && m.Contract:
			kind = "offline, contract"
		case m.Offline:
			kind = "offline"
		case m.Contract:
			kind = "contract"
		}
		item := m.Name + ": " + kind
		for _, t := range m.Rewrites {
			item += ", rewrites " + t
			if b, ok := d.TableBytes[t]; ok {
				item += " (" + bytes(b) + ")"
			}
		}
		res.Items = append(res.Items, item)
		if m.Contract && d.Name == "hagane" {
			for _, p := range f.Processes {
				if p.Schema < m.Version {
					breaks = append(breaks, fmt.Sprintf("%s on %s (%s, schema %05d)", p.Kind, p.Host, p.Release, p.Schema))
				}
			}
		}
	}
	res.Status, res.Detail = Warn, fmt.Sprintf("%d pending", len(d.Pending))
	if len(breaks) > 0 && !maint {
		res.Status = Block
		res.Detail = "a pending contract migration breaks processes still running: " + strings.Join(slices.Compact(breaks), "; ") +
			". Finish rolling the release before this one first."
	}
	return res
}

func bytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func postgres(d Database, c Compat) Result {
	res := Result{Check: "postgres: " + d.Name, Status: Pass, Detail: "PostgreSQL " + pgVersion(d.Postgres)}
	var block, warn []string
	if d.Postgres > 0 && d.Postgres < c.MinPostgres {
		block = append(block, fmt.Sprintf("PostgreSQL %s is older than %s, the oldest this release supports", pgVersion(d.Postgres), pgVersion(c.MinPostgres)))
	}
	if len(d.Missing) > 0 {
		block = append(block, "extensions not available: "+strings.Join(d.Missing, ", "))
	}
	if !d.CanMigrate {
		block = append(block, "the migrator can't create in the database")
	}
	if len(d.LongTransactions) > 0 {
		warn = append(warn, fmt.Sprintf("%d transactions open for over a minute would hold up the migrations", len(d.LongTransactions)))
		res.Items = append(res.Items, d.LongTransactions...)
	}
	if d.StandbyLag > 10*time.Second {
		warn = append(warn, "a standby is "+d.StandbyLag.Round(time.Second).String()+" behind")
	}
	switch {
	case len(block) > 0:
		res.Status, res.Detail = Block, strings.Join(append(block, warn...), "; ")
	case len(warn) > 0:
		res.Status, res.Detail = Warn, strings.Join(warn, "; ")
	}
	return res
}

func pgVersion(n int) string {
	if n == 0 {
		return "unknown"
	}
	return fmt.Sprintf("%d.%d", n/10000, n%10000)
}

// Gitdb is gitdb's answer to AdminService.GetVersion.
type Gitdb struct {
	Version string `json:"version,omitempty"`
	// Schema is gitdb's database's, BinarySchema the answering router's
	// build's, MinBinary the oldest build's that may run against it.
	Schema       int64  `json:"schema"`
	BinarySchema int64  `json:"binary_schema"`
	MinBinary    int64  `json:"min_binary"`
	ReadOnly     bool   `json:"read_only"`
	Source       string `json:"source,omitempty"`
	Reason       string `json:"reason,omitempty"`
	// TooOld: gitdb has no GetVersion, so it predates its read-only switch.
	TooOld bool  `json:"too_old,omitempty"`
	Err    error `json:"-"`
}

func gitdb(f Facts, c Compat) Result {
	g := f.Gitdb
	res := Result{Check: "gitdb", Status: Pass}
	switch {
	case !f.GitdbConfigured:
		res.Detail = "not used by this cell (HAGANE_GITDB_ADDR is unset)"
	case g.TooOld:
		res.Status = Block
		res.Detail = fmt.Sprintf("gitdb predates GetVersion: upgrade gitdb to a release with schema %d or newer first", c.MinGitdbSchema)
	case g.Err != nil:
		res.Status = Block
		res.Detail = "gitdb didn't answer GetVersion: " + g.Err.Error()
	case g.Schema < c.MinGitdbSchema:
		res.Status = Block
		res.Detail = fmt.Sprintf("gitdb's schema is %d; this release needs %d or newer: upgrade gitdb first", g.Schema, c.MinGitdbSchema)
	case g.BinarySchema < g.Schema:
		res.Status = Warn
		res.Detail = fmt.Sprintf("gitdb %s, schema %d: its routers are older than its schema (%d), so a rollout is unfinished", g.Version, g.Schema, g.BinarySchema)
	case g.ReadOnly && g.Source != "hagane":
		res.Status = Warn
		res.Detail = fmt.Sprintf("gitdb %s, schema %d, is read-only (%s: %s)", g.Version, g.Schema, g.Source, g.Reason)
	default:
		res.Detail = fmt.Sprintf("gitdb %s, schema %d", g.Version, g.Schema)
	}
	return res
}

func backups(f Facts) Result {
	res := Result{Check: "backups", Status: Pass}
	b := f.Backups
	block := func(why string) Result {
		res.Status, res.Detail = Block, why
		if f.AllowNoBackup {
			res.Status, res.Detail = Warn, why+" (--allow-no-backup)"
		}
		return res
	}
	switch {
	case b.Err != nil:
		return block("can't be read: " + b.Err.Error())
	case !b.Configured:
		return block("no database archives its WAL, so nothing could be restored if the upgrade goes wrong")
	case !b.Restorable:
		return block("not every database can be restored (hagane backup status)")
	case b.RestorableAge > time.Hour:
		return block("the newest point every database can be restored to is " + b.RestorableAge.Round(time.Minute).String() + " old")
	case b.NewestCut.IsZero() || f.Now.Sub(b.NewestCut) > 15*time.Minute:
		res.Status, res.Detail = Warn, "the newest cut is over 15 minutes old: a restore would land on the WAL's latest point, not a cut"
	default:
		res.Detail = "every database can be restored to " + b.RestorableAge.Round(time.Second).String() + " ago"
	}
	return res
}

func restoreGate(f Facts) Result {
	if f.Restore != nil {
		return Result{Check: "restore", Status: Block, Detail: f.Restore.Error()}
	}
	return Result{Check: "restore", Status: Pass, Detail: "no restore waits to be reconciled"}
}

func known(name string, c Compat) bool {
	if strings.HasPrefix(name, "HAGANE_TEST_") {
		return true
	}
	for _, k := range c.KnownEnv {
		if name == k || strings.HasSuffix(k, "_") && strings.HasPrefix(name, k) || strings.HasPrefix(name, k+"_") {
			return true
		}
	}
	return false
}

func config(f Facts, c Compat) Result {
	res := Result{Check: "config", Status: Pass, Detail: "every variable this release needs is set"}
	var missing, unknown, renamed []string
	for _, r := range c.RequiredEnv {
		if !slices.Contains(f.Env, r) {
			missing = append(missing, r)
		}
	}
	for _, e := range f.Env {
		switch to, ok := c.Renamed[e]; {
		case ok:
			renamed = append(renamed, e+" is now "+to)
		case !known(e, c):
			unknown = append(unknown, e)
		}
	}
	switch {
	case len(missing) > 0:
		res.Status, res.Detail = Block, "not set: "+strings.Join(missing, ", ")
	case len(renamed) > 0 || len(unknown) > 0:
		res.Status = Warn
		var parts []string
		if len(renamed) > 0 {
			parts = append(parts, strings.Join(renamed, "; "))
		}
		if len(unknown) > 0 {
			parts = append(parts, "not read by this release: "+strings.Join(unknown, ", "))
		}
		res.Detail = strings.Join(parts, "; ")
	}
	return res
}

func services(f Facts) Result {
	res := Result{Check: "services", Status: Pass, Detail: "every service answers"}
	var block, warn []string
	for _, s := range f.Services {
		if s.Err == nil {
			res.Items = append(res.Items, s.Name+": ok")
			continue
		}
		res.Items = append(res.Items, s.Name+": "+s.Err.Error())
		if s.Required {
			block = append(block, s.Name)
		} else {
			warn = append(warn, s.Name)
		}
	}
	switch {
	case len(block) > 0:
		res.Status, res.Detail = Block, "unreachable: "+strings.Join(append(block, warn...), ", ")
	case len(warn) > 0:
		res.Status, res.Detail = Warn, "unreachable: "+strings.Join(warn, ", ")
	case len(f.Services) == 0:
		res.Detail = "none configured"
	}
	return res
}

func inFlight(f Facts) Result {
	res := Result{Check: "work in flight", Status: Pass, Detail: "nothing long is running"}
	var kinds []string
	for k, n := range f.InFlight {
		if n > 0 {
			kinds = append(kinds, fmt.Sprintf("%d %s", n, k))
		}
	}
	slices.Sort(kinds)
	if len(kinds) > 0 {
		res.Status, res.Detail = Warn, strings.Join(kinds, ", ")+" running: they resume after the upgrade, but take longer"
	}
	return res
}

func maintenanceState(f Facts, maint bool, why string) Result {
	res := Result{Check: "maintenance", Status: Pass, Detail: "off"}
	st := f.Maintenance
	on := st.Mode != maintenance.Off
	switch {
	case maint && on:
		res.Status = Block
		res.Detail = fmt.Sprintf("the upgrade needs a maintenance window (%s), and the cell is in one already (%s: %s): end it, "+
			"or run the plan's steps after the first by hand", why, st.Mode, st.Reason)
	case maint:
		res.Detail = "the upgrade needs a maintenance window: " + why
	case on:
		res.Status, res.Detail = Warn, fmt.Sprintf("the cell is in maintenance (%s: %s); the upgrade itself doesn't need it", st.Mode, st.Reason)
	}
	return res
}

func steps(p Plan, f Facts) []string {
	var s []string
	if p == Blocked {
		return []string{"fix what blocks, then run hagane upgrade check again"}
	}
	if f.GitdbConfigured {
		s = append(s, "if gitdb's release changes: gitdb-admin migrate up, then roll gitdb's routers and nodes")
	}
	if p == Maintenance {
		s = append(s, fmt.Sprintf("hagane maintenance on --drain 10m --reason %q --wait", "upgrade to "+f.Release))
	}
	s = append(s, "hagane migrate", "roll Hagane's API replicas, then the search nodes", "roll the registry (hagane registry)")
	if p == Maintenance {
		s = append(s, "hagane maintenance off")
	}
	return s
}
