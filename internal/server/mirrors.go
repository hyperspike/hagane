package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Mirrors (docs/design/everyday.md, D9, 00271): gitdb fetches a pull
// mirror and pushes a push mirror; Hagane keeps the schedule and the
// sealed secret, lending it to gitdb's secret store for one run.

const (
	mirrorEveryDefault = 8 * time.Hour
	mirrorPushEvery    = time.Hour
	mirrorLease        = 15 * time.Minute
	mirrorBatch        = 10
)

// scpRemote is git's user@host:path.
func scpRemote(u string) (host string, ok bool) {
	at, rest, found := strings.Cut(u, "@")
	if !found {
		rest = at
	}
	host, p, found := strings.Cut(rest, ":")
	if !found || host == "" || p == "" || strings.Contains(host, "/") {
		return "", false
	}
	return host, true
}

// mirrorURL checks a remote: https (http only for tests), or SSH with
// known_hosts; no credentials in it; and, unless the operator allows
// private addresses, a host that resolves only to public ones.
func (s *Server) mirrorURL(ctx context.Context, raw string, knownHosts []string) error {
	bad := func(why string) error { return invalid("url", why) }
	var host string
	switch u, err := url.Parse(raw); {
	case err == nil && (u.Scheme == "https" || u.Scheme == "http" && s.imports.Insecure):
		if u.User != nil {
			return bad("put the user in username and the password in secret, not in the URL")
		}
		host = u.Hostname()
	case err == nil && u.Scheme == "ssh":
		host = u.Hostname()
		if len(knownHosts) == 0 {
			return invalid("known_hosts", "an SSH remote needs its host keys")
		}
	case err != nil || u.Scheme == "":
		h, ok := scpRemote(raw)
		if !ok {
			return bad("an https:// URL or an SSH remote")
		}
		if len(knownHosts) == 0 {
			return invalid("known_hosts", "an SSH remote needs its host keys")
		}
		host = h
	default:
		return bad("an https:// URL or an SSH remote")
	}
	if host == "" {
		return bad("no host")
	}
	if s.imports.Insecure {
		return nil
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(ips) == 0 {
		return bad("its host doesn't resolve from here")
	}
	for _, ip := range ips {
		if !egress.Public(ip.IP) {
			return bad("its host is a private address, which mirrors don't reach")
		}
	}
	return nil
}

func mirrorAPI(m db.RepoMirrorsRow) api.RepoMirror {
	out := api.RepoMirror{Id: m.ID, Direction: api.RepoMirrorDirection(m.Direction), Url: m.Url, Username: m.Username, HasSecret: m.HasSecret,
		KnownHosts: m.KnownHosts, EverySeconds: int(m.EverySecs), Prune: m.Prune, Enabled: m.Enabled, CreatedAt: m.CreatedAt, NextAt: m.NextAt,
		LastError: m.LastError, Failures: int(m.Failures)}
	if out.KnownHosts == nil {
		out.KnownHosts = []string{}
	}
	if m.LastAt != nil {
		out.LastAt = *m.LastAt
	}
	if m.LastStatus != nil {
		out.LastStatus = api.RepoMirrorLastStatus(*m.LastStatus)
	}
	return out
}

func (s *Server) mirrorOf(ctx context.Context, rid, id uuid.UUID) (api.RepoMirror, error) {
	ms, err := q(ctx).RepoMirrors(ctx, rid)
	if err != nil {
		return api.RepoMirror{}, internalError(err)
	}
	for _, m := range ms {
		if m.ID == id {
			return mirrorAPI(m), nil
		}
	}
	return api.RepoMirror{}, problem(http.StatusNotFound, "not_found", "The repository has no such mirror.")
}

func (s *Server) ListRepoMirrors(ctx context.Context, _ api.ListRepoMirrorsRequestObject) (api.ListRepoMirrorsResponseObject, error) {
	ms, err := q(ctx).RepoMirrors(ctx, uuid.MustParse(s.repoFrom(ctx).ID))
	if err != nil {
		return nil, internalError(err)
	}
	out := api.RepoMirrorList{Items: []api.RepoMirror{}}
	for _, m := range ms {
		out.Items = append(out.Items, mirrorAPI(m))
	}
	return api.ListRepoMirrors200JSONResponse(out), nil
}

func (s *Server) CreateRepoMirror(ctx context.Context, req api.CreateRepoMirrorRequestObject) (api.CreateRepoMirrorResponseObject, error) {
	r, b := s.repoFrom(ctx), req.Body
	if r.Archived {
		return nil, problem(http.StatusConflict, "archived", "The repository is archived.")
	}
	if b.Direction != api.CreateMirrorPull && b.Direction != api.CreateMirrorPush {
		return nil, invalid("direction", "pull or push")
	}
	// A push mirror sends every file elsewhere.
	if b.Direction == api.CreateMirrorPush {
		if hid, err := s.hidden(ctx); err != nil {
			return nil, err
		} else if hid != nil {
			return nil, problem(http.StatusForbidden, "hidden_from_agents", "This repository hides files from agents, so an agent can't mirror it elsewhere.")
		}
	}
	if err := s.mirrorURL(ctx, b.Url, b.KnownHosts); err != nil {
		return nil, err
	}
	every := int32(mirrorEveryDefault / time.Second)
	if b.Direction == api.CreateMirrorPush {
		every = int32(mirrorPushEvery / time.Second)
	}
	if b.EverySeconds != 0 {
		every = int32(b.EverySeconds) // #nosec G115 -- the spec bounds every_seconds to 600-604800
	}
	id := uuid.New()
	sealed := ""
	if b.Secret != "" {
		var err error
		if sealed, err = s.sealSecret(ctx, "repo_mirrors", "secret", id, b.Secret); err != nil {
			return nil, err
		}
	}
	prune := true
	if b.Prune != nil {
		prune = *b.Prune
	}
	rid := uuid.MustParse(r.ID)
	kh := b.KnownHosts
	if kh == nil {
		kh = []string{}
	}
	_, err := q(ctx).CreateRepoMirror(ctx, db.CreateRepoMirrorParams{ID: id, RepoID: rid, Direction: string(b.Direction), Url: b.Url,
		Username: b.Username, Secret: sealed, KnownHosts: kh, EverySecs: every, Prune: prune, At: s.now()})
	switch {
	case store.IsUniqueViolation(err, "repo_mirrors_one_pull"):
		return nil, problem(http.StatusConflict, "mirror_exists", "The repository is mirrored from somewhere already.")
	case store.IsConstraint(err, "repo_mirrors_limit"):
		return nil, problem(http.StatusConflict, "too_many_mirrors", "A repository has at most 10 push mirrors.")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"mirror": id, "direction": b.Direction, "url": b.Url}
	m, err := s.mirrorOf(ctx, rid, id)
	if err != nil {
		return nil, err
	}
	return api.CreateRepoMirror201JSONResponse(m), nil
}

func (s *Server) UpdateRepoMirror(ctx context.Context, req api.UpdateRepoMirrorRequestObject) (api.UpdateRepoMirrorResponseObject, error) {
	r, b := s.repoFrom(ctx), req.Body
	rid := uuid.MustParse(r.ID)
	was, err := s.mirrorOf(ctx, rid, req.Id)
	if err != nil {
		return nil, err
	}
	p := db.UpdateRepoMirrorParams{ID: req.Id, RepoID: rid, Enabled: b.Enabled, Prune: b.Prune, Username: b.Username, KnownHosts: deref(b.KnownHosts)}
	if b.KnownHosts != nil {
		if err := s.mirrorURL(ctx, was.Url, *b.KnownHosts); err != nil {
			return nil, err
		}
	}
	if b.EverySeconds != nil {
		e := int32(*b.EverySeconds) // #nosec G115 -- the spec bounds every_seconds to 600-604800
		p.EverySecs = &e
	}
	if b.Secret != nil {
		sealed := ""
		if *b.Secret != "" {
			if sealed, err = s.sealSecret(ctx, "repo_mirrors", "secret", req.Id, *b.Secret); err != nil {
				return nil, err
			}
		}
		p.Secret = &sealed
	}
	if _, err := q(ctx).UpdateRepoMirror(ctx, p); err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"mirror": req.Id, "enabled": b.Enabled, "every_seconds": b.EverySeconds,
		"secret_changed": b.Secret != nil}
	m, err := s.mirrorOf(ctx, rid, req.Id)
	if err != nil {
		return nil, err
	}
	return api.UpdateRepoMirror200JSONResponse(m), nil
}

func (s *Server) DeleteRepoMirror(ctx context.Context, req api.DeleteRepoMirrorRequestObject) (api.DeleteRepoMirrorResponseObject, error) {
	r := s.repoFrom(ctx)
	n, err := q(ctx).DeleteRepoMirror(ctx, db.DeleteRepoMirrorParams{ID: req.Id, RepoID: uuid.MustParse(r.ID)})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The repository has no such mirror.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"mirror": req.Id}
	return api.DeleteRepoMirror204Response{}, nil
}

func (s *Server) SyncRepoMirror(ctx context.Context, req api.SyncRepoMirrorRequestObject) (api.SyncRepoMirrorResponseObject, error) {
	r := s.repoFrom(ctx)
	n, err := q(ctx).SyncRepoMirror(ctx, db.SyncRepoMirrorParams{ID: req.Id, RepoID: uuid.MustParse(r.ID), At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, problem(http.StatusNotFound, "not_found", "The repository has no such mirror, or it's turned off.")
	}
	st := stateFrom(ctx)
	st.resource, st.detail = "repo:"+r.ID, map[string]any{"mirror": req.Id}
	return api.SyncRepoMirror202Response{}, nil
}

// RunMirrors runs the mirrors that are due, every so often, until ctx ends.
func (s *Server) RunMirrors(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := metrics.Run(ctx, "mirrors", s.Mirrors); err != nil && ctx.Err() == nil {
			slog.ErrorContext(ctx, "mirrors", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Mirrors runs every mirror due now, a batch at a time.
func (s *Server) Mirrors(ctx context.Context) error {
	for {
		lease, now := uuid.New(), s.now()
		var due []db.MirrorClaimRow
		err := s.serviceTx(ctx, func(qs *db.Queries) (err error) {
			due, err = qs.MirrorClaim(ctx, db.MirrorClaimParams{Now: now, Until: now.Add(mirrorLease), Lease: lease, Lim: mirrorBatch})
			return err
		})
		if err != nil || len(due) == 0 {
			return err
		}
		for _, m := range due {
			status, why := s.runMirror(ctx, m, lease)
			next := now.Add(time.Duration(m.EverySecs) * time.Second)
			if status == "failed" {
				back := min(10*time.Minute<<min(m.Failures, 8), 24*time.Hour)
				next = now.Add(back)
				slog.WarnContext(ctx, "mirrors: a run failed", "mirror", m.ID, "repo", m.RepoID, "err", why)
			}
			if err := s.serviceTx(ctx, func(qs *db.Queries) error {
				_, err := qs.MirrorDone(ctx, db.MirrorDoneParams{ID: m.ID, Lease: lease, At: s.now(), Status: status, Error: why, Next: next})
				return err
			}); err != nil {
				return err
			}
		}
		if len(due) < mirrorBatch {
			return nil
		}
	}
}

// runMirror fetches or pushes one mirror: its secret opened, lent to
// gitdb's store for the run, and taken back.
func (s *Server) runMirror(ctx context.Context, m db.MirrorClaimRow, lease uuid.UUID) (status, why string) {
	rm := MirrorRemote{URL: m.Url, Username: m.Username, KnownHosts: m.KnownHosts, Prune: m.Prune}
	run := func() (int, []string, error) {
		k := RepoKey{ID: m.RepoID.String(), GitdbID: m.GitdbID}
		if m.Direction == "pull" {
			return s.git.MirrorFetch(AsService(ctx), k, rm)
		}
		return s.git.MirrorPush(AsService(ctx), k, rm)
	}
	var rejected []string
	var err error
	if m.Secret == "" {
		_, rejected, err = run()
	} else {
		err = s.lendMirrorSecret(ctx, m, lease, func(ref string) error {
			rm.SecretRef = ref
			var e error
			_, rejected, e = run()
			return e
		})
	}
	switch {
	case err != nil:
		var p *Problem
		if errors.As(err, &p) {
			return "failed", p.Detail
		}
		return "failed", err.Error()
	case len(rejected) > 0:
		return "partial", "Refused: " + strings.Join(rejected, "; ")
	}
	return "ok", ""
}

func (s *Server) lendMirrorSecret(ctx context.Context, m db.MirrorClaimRow, lease uuid.UUID, f func(ref string) error) error {
	if s.imports.Handoff == nil {
		return errors.New("this server can't lend gitdb a credential: its operator sets HAGANE_IMPORT_SECRETS")
	}
	plain, err := s.seal.Open(ctx, m.Secret, secrets.AAD("repo_mirrors", "secret", m.ID.String()))
	if err != nil {
		return fmt.Errorf("opening the mirror's secret: %w", err)
	}
	name := "hagane-mirror-" + lease.String()
	ref, err := s.imports.Handoff.Put(ctx, name, plain)
	if err != nil {
		return fmt.Errorf("lending gitdb the credential: %w", err)
	}
	defer func() {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		defer cancel()
		if err := s.imports.Handoff.Delete(dctx, name); err != nil {
			slog.Error("mirrors: a credential is still in the secret store", "name", name, "err", err)
		}
	}()
	return f(ref)
}

// serviceTx runs f in a transaction of no principal, for the SECURITY
// DEFINER functions workers call.
func (s *Server) serviceTx(ctx context.Context, f func(*db.Queries) error) error {
	tx, qs, err := s.store.Tx(ctx, store.Caller{}, false)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := f(qs); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
