package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/geoip"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Security signals, slice 1 (docs/design/security-signals.md §2): clones
// and fetches from gitdb's git access stream, refusals at gitdb's door,
// and downloads Hagane serves itself (LFS, the registry, archives and
// release files). Signals go to their own database (internal/signals);
// an hour of them is anchored in the audit chain once it has passed.

// GitAccessRecord is one record of gitdb's git access stream
// (EventService.StreamGitAccess): an upload-pack exchange, or a refusal.
type GitAccessRecord struct {
	ID                   int64
	At                   time.Time
	Repo                 int64 // gitdb's id; 0 when the path named none
	RepoPath             string
	Principal, ActingFor int64 // gitdb's ids; 0 for anonymous, none
	// Credential is gitdb's id of the credential used: for AuthMethod
	// ssh_key, a user's SSH key (user_ssh_keys.gitdb_id) or a deploy key.
	// 0 for certificates and federated or issuer tokens.
	Credential          int64
	AuthMethod          string
	Transport, Service  string
	Kind                string // clone, fetch, ls-refs, advertise, push, auth
	Wants, Haves        int32
	Shallow, Filter     bool
	BytesIn, BytesOut   int64
	Duration            time.Duration
	Outcome             string // ok, refused, unavailable, error
	Reason, Detail, Ref string
	ClientIP, UserAgent string
	GitProtocol         string
}

// GitAccessStream is the part of gitdb that streams git access. A Git
// without it records no clones or fetches.
type GitAccessStream interface {
	// StreamGitAccess sends fn every git access record committed after
	// cursor (none: from now on), in batches with the cursor to resume
	// after them, as the service account. It returns when ctx ends, fn
	// fails, or the stream does. ErrCursorLost: start again from now.
	StreamGitAccess(ctx context.Context, cursor string, fn func([]GitAccessRecord, string) error) error
}

const (
	gitAccessStream = "git_access"
	anchorCursor    = "signals.anchor"
	// anchorGrace is how long after an hour ends before it is anchored:
	// a batch begun in the hour commits within it.
	anchorGrace = time.Minute
)

// RunSignals runs the signal workers until ctx ends: the writer, the git
// access consumer, the detector, and once a minute the anchors and, once a
// day, partitions and retention. Every replica writes its own signals;
// the rest runs on one replica at a time (leader). Without a signals
// database it returns at once.
func (s *Server) RunSignals(ctx context.Context) {
	if s.sigStore == nil {
		return
	}
	go s.signals.Run(ctx)
	if gs, ok := s.git.(GitAccessStream); ok {
		go func() {
			for ctx.Err() == nil {
				wait := time.Second
				led, err := s.leader(ctx, "signals.git_access", func(ctx context.Context) error { return s.ConsumeGitAccess(ctx, gs) })
				if err != nil && !errors.Is(err, context.Canceled) {
					slog.Warn("signals: the git access stream stopped", "err", err)
				}
				if !led && err == nil {
					wait = 15 * time.Second // another replica's
				}
				select {
				case <-ctx.Done():
				case <-time.After(wait):
				}
			}
		}()
	}
	go s.RunDetect(ctx)
	var maintained time.Time
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if now := s.now(); now.Sub(maintained) >= 24*time.Hour || now.YearDay() != maintained.YearDay() {
			if led, err := s.leader(ctx, "signals.maintain", s.MaintainSignals); err != nil {
				slog.Warn("signals: maintenance", "err", err)
			} else if led {
				maintained = now
			}
		}
		if _, err := s.leader(ctx, "signals.anchor", s.AnchorSignals); err != nil && ctx.Err() == nil {
			slog.Warn("signals: anchoring", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// MaintainSignals makes the coming days' partitions and applies each
// enterprise's retention, which a legal hold suspends.
func (s *Server) MaintainSignals(ctx context.Context) error {
	rows, err := s.store.Queries().SignalsRetention(ctx)
	if err != nil {
		return err
	}
	ret, held := map[uuid.UUID]int{}, map[uuid.UUID]bool{}
	for _, r := range rows {
		ret[r.EnterpriseID] = int(r.Days)
		if r.Held {
			held[r.EnterpriseID] = true
		}
	}
	return s.sigStore.Maintain(ctx, s.now(), ret, held)
}

// AnchorSignals anchors every whole hour not yet anchored, oldest first:
// for each enterprise with signals recorded in it, a signals.anchored
// audit record with the hour's digest. The first run starts with the hour
// it is in.
func (s *Server) AnchorSignals(ctx context.Context) error {
	qs := s.store.Queries()
	cur, err := qs.PushCursor(ctx, anchorCursor)
	if err != nil {
		return err
	}
	now := s.now().UTC()
	next := now.Truncate(time.Hour)
	if cur != "" {
		if next, err = time.Parse(time.RFC3339, cur); err != nil {
			return err
		}
	} else if err := qs.PushSetCursor(ctx, db.PushSetCursorParams{Name: anchorCursor, Cursor: next.Format(time.RFC3339), At: now}); err != nil {
		return err
	}
	for !next.Add(time.Hour + anchorGrace).After(now) {
		end := next.Add(time.Hour)
		ds, err := s.sigStore.Digests(ctx, next, end)
		if err != nil {
			return err
		}
		tx, err := s.store.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		q := db.New(tx)
		for _, d := range ds {
			detail, err := json.Marshal(map[string]any{"from": next.Format(time.RFC3339), "to": end.Format(time.RFC3339),
				"rows": d.Rows, "classes": d.Classes, "sha256": d.SHA256})
			if err == nil {
				err = q.SignalsAnchor(ctx, db.SignalsAnchorParams{EnterpriseID: d.EnterpriseID, Detail: detail, At: now})
			}
			if err != nil {
				_ = tx.Rollback(ctx)
				return err
			}
		}
		if err := q.PushSetCursor(ctx, db.PushSetCursorParams{Name: anchorCursor, Cursor: end.Format(time.RFC3339), At: now}); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		next = end
	}
	return nil
}

// ConsumeGitAccess handles gitdb's git access stream from the stored
// cursor until it ends. Each batch is written to the signals database
// before the cursor moves, so a record is lost only if gitdb's retention
// passes it; a crash between the two writes a batch twice.
func (s *Server) ConsumeGitAccess(ctx context.Context, gs GitAccessStream) error {
	qs := s.store.Queries()
	cur, err := qs.PushCursor(ctx, gitAccessStream)
	if err != nil {
		return err
	}
	// A key's place is written once an hour, by the record's time: this
	// worker is the only one reading the stream.
	sights := &gate{window: time.Hour}
	err = gs.StreamGitAccess(AsService(ctx), cur, func(recs []GitAccessRecord, next string) error {
		batch := make([]signals.Signal, 0, len(recs))
		m := signalMapper{qs: qs, repos: map[int64]*db.SignalRepoRow{}, principals: map[[2]int64]*db.SignalPrincipalRow{},
			keys: map[int64]*db.SignalSSHKeyRow{}}
		for _, rec := range recs {
			g, ok, err := m.gitAccess(ctx, rec)
			if err != nil {
				return err
			}
			key, err := m.sshKey(ctx, rec)
			if err != nil {
				return err
			}
			if key != nil {
				g.CredentialID = &key.ID
			}
			// A push that went through is in the audit log, from the ref
			// stream; its record here is for the sighting only.
			if ok && (rec.Kind != "push" || rec.Outcome != "ok") {
				s.enrich(ctx, &g)
				batch = append(batch, g)
			}
			// The key used on the org's repo: the org's owners see from
			// where (§7.2).
			if ok && g.OrgID != nil && key != nil && g.EnterpriseID == key.EnterpriseID {
				if o, sighted := s.sshOrgSighting(rec, key, *g.OrgID, sights); sighted {
					s.enrich(ctx, &o)
					batch = append(batch, o)
				}
			}
			if u, sighted := s.sshSighting(rec, key, sights); sighted {
				if ok && g.EnterpriseID == u.EnterpriseID {
					u.OrgID, u.RepoID = g.OrgID, g.RepoID
				}
				s.enrich(ctx, &u)
				batch = append(batch, u)
			}
		}
		if err := s.sigStore.Insert(ctx, batch); err != nil {
			return err
		}
		return qs.PushSetCursor(ctx, db.PushSetCursorParams{Name: gitAccessStream, Cursor: next, At: s.now()})
	})
	if errors.Is(err, ErrCursorLost) {
		slog.Warn("signals: the git access cursor is lost; starting again from now")
		return qs.PushSetCursor(ctx, db.PushSetCursorParams{Name: gitAccessStream, Cursor: "", At: s.now()})
	}
	return err
}

// signalMapper turns gitdb's ids into Hagane's, once per batch.
type signalMapper struct {
	qs         *db.Queries
	repos      map[int64]*db.SignalRepoRow
	principals map[[2]int64]*db.SignalPrincipalRow
	keys       map[int64]*db.SignalSSHKeyRow
}

// sshKey is the user SSH key rec authenticated with, nil for none (another
// kind of credential, a deploy key, a key since removed, or a refusal of
// the key itself). Its first record in a batch records the use, moving
// the key's last_used_at on; the row keeps the use before it.
func (m *signalMapper) sshKey(ctx context.Context, rec GitAccessRecord) (*db.SignalSSHKeyRow, error) {
	if rec.AuthMethod != "ssh_key" || rec.Credential == 0 || rec.Principal == 0 || rec.Reason == "unauthenticated" {
		return nil, nil
	}
	if k, ok := m.keys[rec.Credential]; ok {
		return k, nil
	}
	rows, err := m.qs.SignalSSHKey(ctx, db.SignalSSHKeyParams{GitdbID: rec.Credential, At: rec.At})
	if err != nil {
		return nil, err
	}
	var k *db.SignalSSHKeyRow
	if len(rows) > 0 {
		k = &rows[0]
	}
	m.keys[rec.Credential] = k
	return k, nil
}

func (m *signalMapper) repo(ctx context.Context, gid int64) (*db.SignalRepoRow, error) {
	if r, ok := m.repos[gid]; ok || gid == 0 {
		return r, nil
	}
	rows, err := m.qs.SignalRepo(ctx, gid)
	if err != nil {
		return nil, err
	}
	var r *db.SignalRepoRow
	if len(rows) > 0 {
		r = &rows[0]
	}
	m.repos[gid] = r
	return r, nil
}

func (m *signalMapper) principal(ctx context.Context, gid, acting int64) (*db.SignalPrincipalRow, error) {
	k := [2]int64{gid, acting}
	if p, ok := m.principals[k]; ok || (gid == 0 && acting == 0) {
		return p, nil
	}
	rows, err := m.qs.SignalPrincipal(ctx, db.SignalPrincipalParams{Principal: gid, ActingFor: acting})
	if err != nil {
		return nil, err
	}
	var p *db.SignalPrincipalRow
	if len(rows) > 0 {
		p = &rows[0]
	}
	m.principals[k] = p
	return p, nil
}

// gitAccess maps one record. A record with neither a Hagane repo nor a
// Hagane principal belongs to no enterprise (an anonymous probe of a path
// that names nothing), and is dropped.
func (m *signalMapper) gitAccess(ctx context.Context, rec GitAccessRecord) (signals.Signal, bool, error) {
	repo, err := m.repo(ctx, rec.Repo)
	if err != nil {
		return signals.Signal{}, false, err
	}
	p, err := m.principal(ctx, rec.Principal, rec.ActingFor)
	if err != nil {
		return signals.Signal{}, false, err
	}
	g := signals.Signal{At: rec.At, Class: signals.GitAccess, Outcome: signals.Allowed, SourceIP: rec.ClientIP, UserAgent: rec.UserAgent,
		Detail: map[string]any{"gitdb_id": rec.ID, "transport": rec.Transport, "service": rec.Service, "kind": rec.Kind,
			"bytes_in": rec.BytesIn, "bytes_out": rec.BytesOut, "duration_ms": rec.Duration.Milliseconds(), "auth_method": rec.AuthMethod}}
	switch {
	case repo != nil:
		g.EnterpriseID, g.OrgID, g.RepoID = repo.EnterpriseID, &repo.OrgID, &repo.ID
	case p != nil:
		g.EnterpriseID = p.EnterpriseID
	default:
		return g, false, nil
	}
	if p != nil {
		g.PrincipalID, g.PrincipalKind = &p.ID, p.Kind
		if p.OnBehalfOf != uuid.Nil {
			g.OnBehalfOf = &p.OnBehalfOf
		}
	}
	switch rec.Outcome {
	case "refused":
		g.Class, g.Outcome = signals.GitRefused, signals.Refused
		g.Detail["reason"] = rec.Reason
		if rec.Detail != "" {
			g.Detail["message"] = rec.Detail
		}
		if rec.Ref != "" {
			g.Detail["ref"] = rec.Ref
		}
	case "ok":
	default:
		g.Outcome = signals.Error
		g.Detail["error"] = rec.Outcome
	}
	if rec.Wants > 0 || rec.Haves > 0 {
		g.Detail["wants"], g.Detail["haves"] = rec.Wants, rec.Haves
	}
	if rec.Shallow {
		g.Detail["shallow"] = true
	}
	if rec.Filter {
		g.Detail["filter"] = true
	}
	if rec.GitProtocol != "" {
		g.Detail["git_protocol"] = rec.GitProtocol
	}
	if repo == nil && rec.RepoPath != "" {
		g.Detail["path"] = rec.RepoPath
	}
	return g, true, nil
}

// signal records a signal about the request's caller: who, with which
// credential, from where. repo names what it was about, if anything; the
// enterprise is the repo's, else the caller's. An anonymous signal about
// no repo belongs to no enterprise, and isn't recorded.
func (s *Server) signal(ctx context.Context, r *http.Request, class string, repo *repoRow, detail map[string]any) {
	if s.signals == nil {
		return
	}
	g := s.signalOf(ctx, r, class, repo, detail)
	s.recordSignal(ctx, g)
	s.sightDownload(ctx, class, repo, g)
}

// signalOf is the signal signal records.
func (s *Server) signalOf(ctx context.Context, r *http.Request, class string, repo *repoRow, detail map[string]any) signals.Signal {
	g := signals.Signal{At: s.now(), Class: class, Outcome: signals.Allowed, Detail: detail}
	if r != nil {
		g.SourceIP, g.UserAgent = sourceIP(r), r.UserAgent()
	} else if st := stateFrom(ctx); st != nil {
		g.SourceIP, g.UserAgent = st.sourceIP, st.userAgent
	}
	if repo != nil {
		g.EnterpriseID = uuid.MustParse(repo.Enterprise)
		org, rid := uuid.MustParse(repo.OrgID), uuid.MustParse(repo.ID)
		g.OrgID, g.RepoID = &org, &rid
	}
	p := principalFrom(ctx)
	c := credentialFrom(ctx)
	if p != nil {
		id := uuid.MustParse(p.ID)
		g.PrincipalID, g.PrincipalKind = &id, p.Kind
		if repo == nil {
			g.EnterpriseID = uuid.MustParse(p.Enterprise)
		}
		if p.OnBehalfOf != "" {
			b := uuid.MustParse(p.OnBehalfOf)
			g.OnBehalfOf = &b
		}
		if c != nil {
			cid := uuid.MustParse(c.ID)
			g.CredentialID = &cid
		}
	}
	return g
}

// sightDownload sights a download's credential. LFS and the registries
// authenticate on their own, not through bearerAuth and authorize: a
// download there is the credential's use, sighted for the enterprise and,
// on the org's repo, for the org's owners (§3.1, §7.2). The API's downloads
// have been already.
func (s *Server) sightDownload(ctx context.Context, class string, repo *repoRow, g signals.Signal) {
	if !downloadClass(class) || authorized(ctx) {
		return
	}
	p, c := principalFrom(ctx), credentialFrom(ctx)
	s.sightFrom(ctx, g.SourceIP, g.UserAgent, p, c)
	if repo != nil && repo.OrgID != "" {
		s.sightOrgFrom(ctx, g.SourceIP, g.UserAgent, p, c, uuid.MustParse(repo.OrgID), g.EnterpriseID, "")
	}
}

// downloadClass says whether class is a download Hagane serves itself.
func downloadClass(class string) bool {
	return class == signals.LFSDownload || class == signals.RegistryPull || class == signals.ArchiveDownload
}

// FlushSignals writes the signals recorded so far, for tests (RunSignals
// writes them in the background).
func (s *Server) FlushSignals(ctx context.Context) error { return s.signals.Drain(ctx) }

// sshSighting is the credential.use signal for an SSH key's use in rec,
// when its place (network, ASN, SSH client) is new for the key this hour,
// or the use wakes a dormant key (§3.1). Its enterprise is the key's
// owner's; its org and repo are the repo's, as for git.access.
func (s *Server) sshSighting(rec GitAccessRecord, k *db.SignalSSHKeyRow, sights *gate) (signals.Signal, bool) {
	if k == nil {
		return signals.Signal{}, false
	}
	network := geoip.Network(rec.ClientIP)
	if network == "" {
		return signals.Signal{}, false
	}
	ua := geoip.UAFamily(rec.UserAgent)
	dormant := 0
	if last := k.LastUsedAt; !last.Equal(time.Unix(0, 0)) && rec.At.Sub(last) >= dormantAfter {
		dormant = int(rec.At.Sub(last) / (24 * time.Hour))
	}
	// Later records in the batch are no longer the wake-up.
	if rec.At.After(k.LastUsedAt) {
		k.LastUsedAt = rec.At
	}
	key := k.ID.String() + "|" + network + "|" + ua
	if asn := s.geo.Lookup(rec.ClientIP, geoip.GeoOff).ASN; asn != 0 {
		key += "|" + itoa64(asn)
	}
	if first, _ := sights.first(key, rec.At); !first && dormant == 0 {
		return signals.Signal{}, false
	}
	id, pid := k.ID, k.PrincipalID
	g := signals.Signal{At: rec.At, EnterpriseID: k.EnterpriseID, Class: signals.CredentialUse, Outcome: signals.Allowed,
		PrincipalID: &pid, PrincipalKind: k.Kind, CredentialID: &id, SourceIP: rec.ClientIP, UserAgent: rec.UserAgent,
		Detail: map[string]any{"network": network, "ua_family": ua, "credential_kind": "ssh_key", "transport": rec.Transport,
			"gitdb_id": rec.ID}}
	if dormant > 0 {
		g.Detail["dormant_days"] = dormant
	}
	if k.OnBehalfOf != uuid.Nil {
		b := k.OnBehalfOf
		g.OnBehalfOf = &b
	}
	return g, true
}

// sshOrgSighting is the org sighting (§7.2) of an SSH key's use in rec on
// org's repo, once an hour a place and org, by the record's time. It isn't
// a signal (signals.OrgSighting), so the use counts once.
func (s *Server) sshOrgSighting(rec GitAccessRecord, k *db.SignalSSHKeyRow, org uuid.UUID, sights *gate) (signals.Signal, bool) {
	network := geoip.Network(rec.ClientIP)
	if network == "" {
		return signals.Signal{}, false
	}
	ua := geoip.UAFamily(rec.UserAgent)
	key := "org|" + org.String() + "|" + k.ID.String() + "|" + network + "|" + ua
	if asn := s.geo.Lookup(rec.ClientIP, geoip.GeoOff).ASN; asn != 0 {
		key += "|" + itoa64(asn)
	}
	if first, _ := sights.first(key, rec.At); !first {
		return signals.Signal{}, false
	}
	id, pid := k.ID, k.PrincipalID
	return signals.Signal{At: rec.At, EnterpriseID: k.EnterpriseID, OrgID: &org, Class: signals.OrgSighting, PrincipalID: &pid,
		PrincipalKind: k.Kind, CredentialID: &id, SourceIP: rec.ClientIP,
		Detail: map[string]any{"network": network, "ua_family": ua}}, true
}
