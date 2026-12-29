package restore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
)

// DefaultGap is how far every counter jumps when no tail was saved: past
// anything plausibly handed out between the cut and the loss
// (docs/design/backup-restore.md §7).
const DefaultGap = 1_000_000

// numbersStep moves each repo's issue and pull request number past what
// was handed out after the cut (the tail's, and gitdb's refs/pull/<n>),
// and every sequence past the tail's, or by the gap with no tail.
func (r *reconciler) numbersStep(ctx context.Context, st *Step) error {
	last := map[string]int64{}
	if r.o.Tail != nil {
		maps.Copy(last, r.o.Tail.Numbers)
	}
	if r.o.Git != nil {
		if err := r.loadRepos(ctx); err != nil {
			return err
		}
		for _, id := range sortedIDs(r.repos) {
			h := r.repos[id]
			if h.Deleted {
				continue
			}
			refs, err := r.o.Git.Refs(ctx, id, "refs/pull/")
			if err != nil {
				return fmt.Errorf("%s's pull refs: %w", h.Path, err)
			}
			for ref := range refs {
				n, err := strconv.ParseInt(strings.SplitN(strings.TrimPrefix(ref, "refs/pull/"), "/", 2)[0], 10, 64)
				if err == nil && n > last[h.ID] {
					last[h.ID] = n
				}
			}
		}
	}
	if r.o.Tail == nil {
		st.found("no tail", "no tail: numbers come from gitdb's pull refs only, and sequences jump by %d", r.o.Gap)
	}
	repos := slices.Sorted(maps.Keys(last))
	lasts := make([]int64, len(repos))
	for i, id := range repos {
		lasts[i] = last[id]
	}
	if r.o.DryRun {
		st.found("numbers", "%d repos' numbers to check against what was handed out", len(repos))
		return nil
	}
	rows, err := r.o.Pool.Query(ctx, `SELECT repo_id::text, was, now_ FROM hagane_restore_numbers($1::uuid[], $2)`, repos, lasts)
	if err != nil {
		return err
	}
	if err := eachRow(rows, func(id string, was, now int64) {
		st.did("numbers", "repo %s: the next number is %d, not %d", id, now+1, was+1)
	}); err != nil {
		return err
	}
	var names []string
	var values []int64
	if r.o.Tail != nil {
		names = slices.Sorted(maps.Keys(r.o.Tail.Sequences))
		for _, n := range names {
			values = append(values, r.o.Tail.Sequences[n])
		}
	}
	rows, err = r.o.Pool.Query(ctx, `SELECT name, was, now_ FROM hagane_restore_sequences($1, $2, $3)`, names, values, r.o.Gap)
	if err != nil {
		return err
	}
	return eachRow(rows, func(name string, was, now int64) {
		st.did("sequences", "%s: from %d to %d", name, was, now)
	})
}

func eachRow(rows pgx.Rows, fn func(string, int64, int64)) error {
	defer rows.Close()
	for rows.Next() {
		var (
			k    string
			a, b int64
		)
		if err := rows.Scan(&k, &a, &b); err != nil {
			return err
		}
		fn(k, a, b)
	}
	return rows.Err()
}

// head is an enterprise's chain where the restore left it.
type head struct {
	id, slug string
	seq      int64
	hash     []byte
}

// done is what an earlier reconcile of this cut already wrote.
type done struct {
	restored map[string]int64          // enterprise → head at the cut
	replayed map[string]map[int64]bool // enterprise → tail seqs replayed
}

func (r *reconciler) done(ctx context.Context) (done, error) {
	d := done{restored: map[string]int64{}, replayed: map[string]map[int64]bool{}}
	rows, err := r.o.Pool.Query(ctx, `SELECT enterprise_id::text, event, coalesce(head, 0), coalesce(replays, 0)
		FROM hagane_restore_done_records($1)`, r.o.Cut)
	if err != nil {
		return d, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			eid, ev       string
			head, replays int64
		)
		if err := rows.Scan(&eid, &ev, &head, &replays); err != nil {
			return d, err
		}
		if ev == "system.restore" {
			d.restored[eid] = head
			continue
		}
		if d.replayed[eid] == nil {
			d.replayed[eid] = map[int64]bool{}
		}
		d.replayed[eid][replays] = true
	}
	return d, rows.Err()
}

// loadHeads reads each enterprise's head at the cut: the restored chain's,
// or, once a system.restore record is in it, the head that record names.
func (r *reconciler) loadHeads(ctx context.Context) ([]head, done, error) {
	d, err := r.done(ctx)
	if err != nil {
		return nil, d, err
	}
	rows, err := r.o.Pool.Query(ctx, `SELECT enterprise_id::text, slug, seq, hash FROM hagane_restore_heads()`)
	if err != nil {
		return nil, d, err
	}
	hs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (head, error) {
		var h head
		err := row.Scan(&h.id, &h.slug, &h.seq, &h.hash)
		return h, err
	})
	if err != nil {
		return nil, d, err
	}
	r.heads = map[string]int64{}
	for _, h := range hs {
		r.heads[h.id] = h.seq
		if at, ok := d.restored[h.id]; ok {
			r.heads[h.id] = at
		}
	}
	return hs, d, nil
}

// chainStep appends one system.restore record to each enterprise's chain
// (§6): linked to the head at the cut, at the seq after everything the
// tail and the anchors had, so no seq names two records; with no tail, by
// the gap. It names the cut, the tail, and the anchors the chain no
// longer reaches.
func (r *reconciler) chainStep(ctx context.Context, st *Step) error {
	hs, d, err := r.loadHeads(ctx)
	if err != nil {
		return err
	}
	byEnt := map[string][]Record{}
	for _, rec := range r.tail {
		byEnt[rec.EnterpriseID] = append(byEnt[rec.EnterpriseID], rec)
	}
	for _, h := range hs {
		if _, ok := d.restored[h.id]; ok {
			st.found("already", "%s: its system.restore record is in the chain already", h.slug)
			continue
		}
		var after []int64
		var tailMax int64
		continues := r.o.Tail == nil || h.seq == 0
		for _, rec := range byEnt[h.id] {
			tailMax = max(tailMax, rec.Seq)
			if rec.Seq > h.seq {
				after = append(after, rec.Seq)
			}
			if rec.Seq == h.seq && strings.EqualFold(strings.TrimPrefix(rec.Hash, `\x`), hex.EncodeToString(h.hash)) {
				continues = true
			}
		}
		if !continues && len(byEnt[h.id]) > 0 && byEnt[h.id][0].Seq <= h.seq {
			st.found("diverged", "%s: the tail's record %d isn't the restored chain's: the tail is from another history", h.slug, h.seq)
		}
		var anchors []int64
		var anchorMax int64
		if r.o.Bucket != nil {
			objs, err := r.o.Bucket.List(ctx, h.id+"/")
			if err != nil {
				return fmt.Errorf("%s's anchors: %w", h.slug, err)
			}
			for _, o := range objs {
				n, err := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(o.Key, h.id+"/"), ".json"), 10, 64)
				if err != nil {
					continue
				}
				anchorMax = max(anchorMax, n)
				if n > h.seq {
					anchors = append(anchors, n)
				}
			}
		}
		seq := max(h.seq, tailMax, anchorMax) + 1
		if r.o.Tail == nil {
			seq = max(h.seq, anchorMax) + r.o.Gap
		}
		detail := map[string]any{
			"cut":             r.o.Cut,
			"head":            map[string]any{"seq": h.seq, "hash": hex.EncodeToString(h.hash)},
			"tail":            nil,
			"anchors_skipped": firstN(anchors, 1000),
		}
		if r.o.Tail != nil {
			detail["tail"] = map[string]any{"location": r.o.TailLocation, "saved_at": r.o.Tail.SavedAt, "records": len(after),
				"first": firstOr(after, 0), "last": lastOr(after, 0)}
		} else {
			detail["no_tail"] = true
			detail["gap"] = r.o.Gap
		}
		st.found("restore", "%s: the chain ends at %d at the cut; %d records after it in the tail, %d anchors past it; the restore record takes %d",
			h.slug, h.seq, len(after), len(anchors), seq)
		if r.o.DryRun {
			continue
		}
		body, err := json.Marshal(detail)
		if err != nil {
			return err
		}
		var got int64
		var hash []byte
		if err := r.o.Pool.QueryRow(ctx, `SELECT seq, hash FROM hagane_restore_chain($1, $2, $3, $4)`, h.id, seq, body, r.now).
			Scan(&got, &hash); err != nil {
			return fmt.Errorf("%s: %w", h.slug, err)
		}
		st.did("restore", "%s: system.restore at %d", h.slug, got)
	}
	return nil
}

func firstN(s []int64, n int) []int64 {
	if s == nil {
		return []int64{}
	}
	return s[:min(len(s), n)]
}

func firstOr(s []int64, d int64) int64 {
	if len(s) == 0 {
		return d
	}
	return s[0]
}

func lastOr(s []int64, d int64) int64 {
	if len(s) == 0 {
		return d
	}
	return s[len(s)-1]
}

// sessionsStep ends every browser session: a session signed out after the
// cut is signed in again in the restored database, so everyone signs in
// again (§5, as Dan decided).
func (r *reconciler) sessionsStep(ctx context.Context, st *Step) error {
	if r.o.DryRun {
		st.found("sign out", "every browser session will end: everyone signs in again")
		return nil
	}
	var n int64
	if err := r.o.Pool.QueryRow(ctx, `SELECT hagane_restore_sign_out($1)`, r.now).Scan(&n); err != nil {
		return err
	}
	st.did("sign out", "ended %d sessions: everyone signs in again", n)
	return nil
}

// keysStep retires every signing key, so that no token signed after the
// cut, which the database no longer knows, still verifies.
func (r *reconciler) keysStep(ctx context.Context, st *Step) error {
	if len(r.o.Keys) == 0 {
		st.found("skipped", "no signing keys given")
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(r.o.Keys)) {
		k := r.o.Keys[name]
		if r.o.DryRun {
			st.found("retire", "%s (%s): every key will be retired, and a new one sign", name, k.Backend())
			continue
		}
		if err := k.RetireAll(ctx); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		st.did("retired", "%s (%s): every key retired; a new one signs", name, k.Backend())
	}
	if !r.o.DryRun && r.o.Keys["registry"] != nil {
		st.did("registry", "give the storage registry the new hagane registry-jwks, and restart it")
	}
	return nil
}

// undoes says which later record undoes a decision, by the key both have.
var undoes = map[string]struct {
	by  []string
	key func(Record) string
}{
	"security.frozen": {[]string{"security.unfrozen"}, func(r Record) string {
		return r.Resource + "|" + deref(r.OrgID) + "|" + detailString(r, "credential_id")
	}},
	"org.member.removed": {[]string{"org.member.set"}, func(r Record) string { return r.Resource + "|" + deref(r.OrgID) }},
	"team.member.removed": {[]string{"team.member.added"}, func(r Record) string {
		return r.Resource + "|" + detailString(r, "principal")
	}},
	"repo.collaborator.removed": {[]string{"repo.collaborator.set"}, func(r Record) string {
		return r.Resource + "|" + strings.ToLower(detailString(r, "login"))
	}},
	"project.collaborator.removed": {[]string{"project.collaborator.set"}, func(r Record) string {
		return r.Resource + "|" + strings.ToLower(detailString(r, "collaborator"))
	}},
	"agent.wag.unbound": {[]string{"agent.wag.bound"}, func(r Record) string { return r.Resource }},
	"user.block.added":  {[]string{"user.block.removed"}, func(r Record) string { return deref(r.ActorID) + "|" + detailString(r, "principal") }},
	"scim.user.updated": {[]string{"scim.user.updated"}, func(r Record) string { return r.Resource }},
	"actions.trust.removed": {[]string{"workflow.run.approved"}, func(r Record) string {
		if r.Event == "workflow.run.approved" {
			return "actions_trust:" + strings.TrimPrefix(r.Resource, "repo:") + "/" + strings.ToLower(detailString(r, "trusted"))
		}
		return strings.ToLower(r.Resource)
	}},
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func detailString(r Record, k string) string {
	var d map[string]any
	if json.Unmarshal(r.Detail, &d) != nil {
		return ""
	}
	switch v := d[k].(type) {
	case string:
		return v
	case nil:
		return ""
	default:
		return fmt.Sprint(v)
	}
}

// replayStep re-applies every security decision the tail recorded after
// the cut (§5), in order, as the system's restore: revocations,
// deprovisioning, removals, freezes, trust and key deletions, IP
// allowlists (each list's last change), erasures. A decision the tail
// later undoes isn't replayed. Each is audited, naming the record.
func (r *reconciler) replayStep(ctx context.Context, st *Step) error {
	if r.o.Tail == nil {
		st.found("no tail", "no tail was saved: decisions after the cut can't be replayed; the SIEM's copies of the audit log have them")
		return nil
	}
	_, d, err := r.loadHeads(ctx)
	if err != nil {
		return err
	}
	var after []int
	for i, rec := range r.tail {
		if rec.Seq > r.heads[rec.EnterpriseID] {
			after = append(after, i)
		}
	}
	// Which are undone later, and which allowlist change is each list's last.
	undone := map[int]bool{}
	lastList := map[string]int{}
	for pos, i := range after {
		rec := r.tail[i]
		if strings.HasSuffix(rec.Event, ".ipallowlist.updated") {
			lastList[rec.EnterpriseID+"|"+deref(rec.OrgID)] = i
		}
		u, ok := undoes[rec.Event]
		if !ok {
			continue
		}
		if rec.Event == "scim.user.updated" && detailString(rec, "change") != "deactivated" {
			continue
		}
		k := u.key(rec)
		for _, j := range after[pos+1:] {
			later := r.tail[j]
			if later.EnterpriseID != rec.EnterpriseID || !slices.Contains(u.by, later.Event) {
				continue
			}
			if later.Event == "scim.user.updated" && detailString(later, "change") != "reactivated" {
				continue
			}
			if u.key(later) == k {
				undone[i] = true
				break
			}
		}
	}
	for _, i := range after {
		rec := r.tail[i]
		if d.replayed[rec.EnterpriseID][rec.Seq] {
			st.count("found already replayed", 1)
			continue
		}
		if undone[i] {
			st.found("undone", "%d %s %s: undone later in the tail, so not replayed", rec.Seq, rec.Event, rec.Resource)
			continue
		}
		if strings.HasSuffix(rec.Event, ".ipallowlist.updated") && lastList[rec.EnterpriseID+"|"+deref(rec.OrgID)] != i {
			continue
		}
		if r.o.DryRun {
			if security[rec.Event] {
				st.found("replay", "%d %s %s", rec.Seq, rec.Event, rec.Resource)
			}
			continue
		}
		var outcome, action, ref string
		if err := r.o.Pool.QueryRow(ctx, `SELECT outcome, gitdb_action, gitdb_ref FROM hagane_restore_replay($1, $2)`,
			[]byte(r.o.Tail.Audit[i]), r.now).Scan(&outcome, &action, &ref); err != nil {
			return fmt.Errorf("replay %d %s: %w", rec.Seq, rec.Event, err)
		}
		if outcome == "" {
			continue
		}
		if action != "" && r.o.Git != nil && !strings.HasPrefix(outcome, "cannot") {
			if err := r.gitdbAction(ctx, action, ref); err != nil {
				return fmt.Errorf("replay %d %s in gitdb (%s %s): %w", rec.Seq, rec.Event, action, ref, err)
			}
			outcome += ", and in gitdb"
		}
		st.did(strings.SplitN(outcome, ":", 2)[0], "%d %s %s: %s", rec.Seq, rec.Event, rec.Resource, outcome)
	}
	return nil
}

// security are the events hagane_restore_replay re-applies, for a dry
// run's report.
var security = map[string]bool{}

func init() {
	for _, e := range []string{"user.token.revoked", "agent.token.revoked", "bot.token.revoked", "user.session.revoked",
		"user.sessions.revoked", "security.credential.revoked", "token.approval.revoked", "agent.deleted", "bot.deleted",
		"scim.user.deleted", "scim.user.updated", "scim.group.updated", "scim.group.deleted", "org.member.removed",
		"team.member.removed", "repo.collaborator.removed", "project.collaborator.removed", "security.frozen",
		"enterprise.agentissuer.deleted", "spiffe.domain.deleted", "actions.trust.removed", "enterprise.sshca.removed",
		"agent.wag.unbound", "agent.wag.workspace.unbound", "user.sshkey.deleted", "repo.deploykey.deleted",
		"user.key.deleted", "enterprise.ipallowlist.updated", "org.ipallowlist.updated", "user.block.added",
		"override.ended", "user.device.revoked", "localaccount.disabled", "localaccount.deleted",
		"localaccount.invitation.revoked", "principal.purged", "repo.purged", "org.purged", "audit.subject.shredded"} {
		security[e] = true
	}
}

func (r *reconciler) gitdbAction(ctx context.Context, action, ref string) error {
	if action == "erase_org" {
		return r.o.Git.EraseOrg(ctx, ref)
	}
	id, err := strconv.ParseInt(ref, 10, 64)
	if err != nil || id == 0 {
		return nil
	}
	switch action {
	case "revoke_ssh_key":
		return r.o.Git.RevokeSSHKey(ctx, id)
	case "disable_ssh_ca":
		return r.o.Git.DisableSSHCA(ctx, id)
	case "purge_repo":
		return r.o.Git.PurgeRepo(ctx, id)
	case "erase_user":
		return r.o.Git.EraseUser(ctx, id)
	}
	return fmt.Errorf("unknown gitdb action %q", action)
}

// scimStep asks for every SCIM provider's full sync, which settles
// membership from the identity provider whatever the tail says. SCIM
// providers push; Hagane can't pull, so the report says whom to ask.
func (r *reconciler) scimStep(ctx context.Context, st *Step) error {
	rows, err := r.o.Pool.Query(ctx, `SELECT enterprise, provider FROM hagane_restore_scim_providers()`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var e, p string
		if err := rows.Scan(&e, &p); err != nil {
			return err
		}
		st.found("full sync", "enterprise %s: start a full sync of identity provider %s (Entra ID: restart provisioning; Okta: push groups again)", e, p)
	}
	return rows.Err()
}
