package server

import (
	"context"
	"crypto/rsa"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/ssh"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// SSH keys (00108): users' own, which log in to git over gitdb's SSH door
// as them, and repos' deploy keys. Hagane keeps each and registers it in
// gitdb, which authenticates the key and asks the AuthzProvider what it
// may do: a key Hagane doesn't have does nothing, so one left in gitdb by
// a request that failed after registering it is harmless.

// DeployKeysUser is the gitdb user deploy keys are registered for: no
// Hagane principal, so nothing but a deploy key's own check allows it
// anything. 00108 reserves the name.
const DeployKeysUser = "hagane-deploy-keys"

// SSHKeyScope is a key's scope in gitdb: a deploy key's repo (gitdb's id)
// and whether it may push. A user's key has none.
type SSHKeyScope struct {
	Repo  int64
	Write bool
}

// GitdbSSHKey is a key gitdb has.
type GitdbSSHKey struct {
	ID          int64
	Fingerprint string
}

// ErrSSHKeyExists: gitdb has a live key with that fingerprint.
var ErrSSHKeyExists = errors.New("gitdb has that SSH key")

// gitSSHKeys registers SSH keys in gitdb: the gitdb adapter does.
type gitSSHKeys interface {
	// ProvisionUser makes a gitdb user (or finds it), as gitUsers'.
	ProvisionUser(ctx context.Context, login string) (int64, string, error)
	AddSSHKey(ctx context.Context, owner, publicKey, description string, scope SSHKeyScope) (int64, error)
	OwnedSSHKeys(ctx context.Context, owner string) ([]GitdbSSHKey, error)
	RevokeSSHKey(ctx context.Context, id int64) error
}

// parsedSSHKey is an authorized_keys line, checked.
type parsedSSHKey struct {
	line, comment, fingerprint string
}

// parseSSHKey reads one authorized_keys line of a kind gitdb accepts.
func parseSSHKey(s string) (parsedSSHKey, *Problem) {
	s = strings.TrimSpace(s)
	if strings.ContainsAny(s, "\r\n") {
		return parsedSSHKey{}, invalid("key", "Give one key, on one line.")
	}
	k, comment, opts, _, err := ssh.ParseAuthorizedKey([]byte(s))
	switch {
	case err != nil:
		return parsedSSHKey{}, invalid("key", `That isn't an SSH public key: give a line such as "ssh-ed25519 AAAA… you@laptop".`)
	case len(opts) > 0:
		return parsedSSHKey{}, invalid("key", "Give the key without authorized_keys options.")
	}
	if _, ok := k.(*ssh.Certificate); ok {
		return parsedSSHKey{}, invalid("key", "That's a certificate: add the key it certifies.")
	}
	switch k.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoSKED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoSKECDSA256:
	case ssh.KeyAlgoRSA:
		ck, ok := k.(ssh.CryptoPublicKey)
		if rk, isRSA := ck.CryptoPublicKey().(*rsa.PublicKey); !ok || !isRSA || rk.N.BitLen() < 2048 {
			return parsedSSHKey{}, invalid("key", "RSA keys must have at least 2048 bits.")
		}
	default:
		return parsedSSHKey{}, invalid("key", "Hagane takes Ed25519, ECDSA and RSA keys, not "+k.Type()+".")
	}
	return parsedSSHKey{line: strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k))), comment: strings.TrimSpace(comment),
		fingerprint: ssh.FingerprintSHA256(k)}, nil
}

func errKeyTaken() *Problem {
	return problem(http.StatusConflict, "key_taken", "That key is already added, as someone's SSH key or as a deploy key.")
}

// registerSSHKey adds k in gitdb for owner. A key gitdb has for owner and
// Hagane doesn't (a failed request's) is revoked and added again, scoped
// afresh.
func (s *Server) registerSSHKey(ctx context.Context, owner string, k parsedSSHKey, desc string, scope SSHKeyScope) (int64, error) {
	gk, ok := s.git.(gitSSHKeys)
	if !ok {
		return 0, problem(http.StatusServiceUnavailable, "not_configured", "This Hagane has no SSH.")
	}
	taken, err := q(ctx).SSHKeyTaken(ctx, k.fingerprint)
	if err != nil {
		return 0, internalError(err)
	}
	if taken {
		return 0, errKeyTaken()
	}
	id, err := gk.AddSSHKey(ctx, owner, k.line, desc, scope)
	if errors.Is(err, ErrSSHKeyExists) {
		keys, lerr := gk.OwnedSSHKeys(ctx, owner)
		if lerr != nil {
			return 0, lerr
		}
		stale := false
		for _, have := range keys {
			if have.Fingerprint == k.fingerprint {
				if err := gk.RevokeSSHKey(ctx, have.ID); err != nil {
					return 0, err
				}
				stale = true
			}
		}
		if !stale {
			return 0, errKeyTaken() // someone else's in gitdb, not Hagane's
		}
		id, err = gk.AddSSHKey(ctx, owner, k.line, desc, scope)
	}
	if errors.Is(err, ErrSSHKeyExists) {
		return 0, errKeyTaken()
	}
	return id, err
}

// unregister revokes a key registered in this request, when Hagane didn't
// keep it after all.
func (s *Server) unregister(ctx context.Context, id int64) {
	gk, ok := s.git.(gitSSHKeys)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := gk.RevokeSSHKey(ctx, id); err != nil {
		slog.WarnContext(ctx, "ssh keys: revoking a key Hagane didn't keep", "gitdb_id", id, "err", err)
	}
}

func (s *Server) revokeSSHKey(ctx context.Context, id int64) error {
	gk, ok := s.git.(gitSSHKeys)
	if !ok {
		return problem(http.StatusServiceUnavailable, "not_configured", "This Hagane has no SSH.")
	}
	return gk.RevokeSSHKey(ctx, id)
}

// keyTitle is the title asked for, or else the key line's comment.
func keyTitle(title *string, k parsedSSHKey) string {
	if title != nil {
		if t := strings.TrimSpace(*title); t != "" {
			return t
		}
	}
	if len(k.comment) > 255 {
		return k.comment[:255]
	}
	return k.comment
}

// --- users' keys ---

func (s *Server) ListSSHKeys(ctx context.Context, _ api.ListSSHKeysRequestObject) (api.ListSSHKeysResponseObject, error) {
	rows, err := q(ctx).ListMySSHKeys(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	out := api.SSHKeyList{Items: make([]api.SSHKey, len(rows))}
	for i, r := range rows {
		out.Items[i] = api.SSHKey{Id: r.ID, Title: r.Title, PublicKey: r.PublicKey, Fingerprint: r.Fingerprint, CreatedAt: r.CreatedAt}
		if r.LastUsedAt != nil {
			out.Items[i].LastUsedAt = r.LastUsedAt.UTC()
		}
	}
	return api.ListSSHKeys200JSONResponse(out), nil
}

func (s *Server) AddSSHKey(ctx context.Context, req api.AddSSHKeyRequestObject) (api.AddSSHKeyResponseObject, error) {
	p := principalFrom(ctx)
	if p == nil || p.Kind != "user" {
		return nil, problem(http.StatusForbidden, "forbidden", "Only users have SSH keys.")
	}
	k, perr := parseSSHKey(req.Body.Key)
	if perr != nil {
		return nil, perr
	}
	title := keyTitle(req.Body.Title, k)
	gid, err := q(ctx).CurrentGitdbID(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	if gid == 0 {
		return nil, problem(http.StatusConflict, "not_in_gitdb", "Your account isn't in gitdb yet. Ask an administrator to sync it.")
	}
	id, err := s.registerSSHKey(ctx, strings.ToLower(p.Login), k, "Hagane: "+title, SSHKeyScope{})
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).AddMySSHKey(ctx, db.AddMySSHKeyParams{Title: title, PublicKey: k.line, Fingerprint: k.fingerprint, GitdbID: id, At: s.now()})
	if err != nil {
		s.unregister(ctx, id)
		switch {
		case store.IsUniqueViolation(err, ""):
			return nil, errKeyTaken()
		case store.IsCode(err, "42501"):
			return nil, problem(http.StatusForbidden, "forbidden", "Add SSH keys from a signed-in session.")
		}
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "ssh_key:" + r.ID.String()
	st.detail = map[string]any{"key_id": r.ID, "fingerprint": r.Fingerprint}
	return api.AddSSHKey201JSONResponse(api.SSHKey{Id: r.ID, Title: r.Title, PublicKey: r.PublicKey, Fingerprint: r.Fingerprint,
		CreatedAt: r.CreatedAt}), nil
}

func (s *Server) DeleteSSHKey(ctx context.Context, req api.DeleteSSHKeyRequestObject) (api.DeleteSSHKeyResponseObject, error) {
	gid, err := q(ctx).RemoveMySSHKey(ctx, db.RemoveMySSHKeyParams{ID: req.KeyId, At: new(s.now())})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	if err := s.revokeSSHKey(ctx, gid); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "ssh_key:" + req.KeyId.String()
	st.detail = map[string]any{"key_id": req.KeyId}
	return api.DeleteSSHKey204Response{}, nil
}

// --- deploy keys ---

func (s *Server) ListDeployKeys(ctx context.Context, _ api.ListDeployKeysRequestObject) (api.ListDeployKeysResponseObject, error) {
	r := s.repoFrom(ctx)
	rows, err := q(ctx).ListDeployKeys(ctx, uuid.MustParse(r.ID))
	if err != nil {
		return nil, internalError(err)
	}
	out := api.DeployKeyList{Items: make([]api.DeployKey, len(rows))}
	for i, k := range rows {
		out.Items[i] = api.DeployKey{Id: k.ID, Title: k.Title, PublicKey: k.PublicKey, Fingerprint: k.Fingerprint, Write: k.Write,
			CreatedAt: k.CreatedAt, CreatedBy: k.CreatedBy}
	}
	return api.ListDeployKeys200JSONResponse(out), nil
}

func (s *Server) AddDeployKey(ctx context.Context, req api.AddDeployKeyRequestObject) (api.AddDeployKeyResponseObject, error) {
	r := s.repoFrom(ctx)
	k, perr := parseSSHKey(req.Body.Key)
	if perr != nil {
		return nil, perr
	}
	title := strings.TrimSpace(req.Body.Title)
	if title == "" {
		return nil, invalid("title", "Give the key a title.")
	}
	if r.GitdbID == 0 {
		return nil, problem(http.StatusConflict, "not_in_gitdb", "This repository isn't in gitdb yet.")
	}
	gk, ok := s.git.(gitSSHKeys)
	if !ok {
		return nil, problem(http.StatusServiceUnavailable, "not_configured", "This Hagane has no SSH.")
	}
	if _, _, err := gk.ProvisionUser(ctx, DeployKeysUser); err != nil {
		return nil, err
	}
	id, err := s.registerSSHKey(ctx, DeployKeysUser, k, "Hagane deploy key: "+r.Owner+"/"+r.Name+": "+title,
		SSHKeyScope{Repo: r.GitdbID, Write: req.Body.Write})
	if err != nil {
		return nil, err
	}
	d, err := q(ctx).AddDeployKey(ctx, db.AddDeployKeyParams{Repo: uuid.MustParse(r.ID), Title: title, PublicKey: k.line,
		Fingerprint: k.fingerprint, Write: req.Body.Write, GitdbID: id, At: s.now()})
	if err != nil {
		s.unregister(ctx, id)
		switch {
		case store.IsUniqueViolation(err, ""):
			return nil, errKeyTaken()
		case store.IsCode(err, "42501"):
			return nil, notFound()
		}
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "deploy_key:" + d.ID.String()
	st.detail = map[string]any{"key_id": d.ID, "fingerprint": d.Fingerprint, "write": d.Write}
	return api.AddDeployKey201JSONResponse(api.DeployKey{Id: d.ID, Title: d.Title, PublicKey: d.PublicKey, Fingerprint: d.Fingerprint,
		Write: d.Write, CreatedAt: d.CreatedAt, CreatedBy: principalFrom(ctx).Login}), nil
}

func (s *Server) DeleteDeployKey(ctx context.Context, req api.DeleteDeployKeyRequestObject) (api.DeleteDeployKeyResponseObject, error) {
	r := s.repoFrom(ctx)
	gid, err := q(ctx).RemoveDeployKey(ctx, db.RemoveDeployKeyParams{ID: req.KeyId, Repo: uuid.MustParse(r.ID), At: new(s.now())})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	if err := s.revokeSSHKey(ctx, gid); err != nil {
		return nil, err
	}
	st := stateFrom(ctx)
	st.resource = "deploy_key:" + req.KeyId.String()
	st.detail = map[string]any{"key_id": req.KeyId}
	return api.DeleteDeployKey204Response{}, nil
}
