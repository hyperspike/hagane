package server

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Signing in from a device (00622, RFC 8628): hags asks for a code at
// POST /oauth/device/code, the person approves it on the page /device,
// and hags polls POST /oauth/token for an 8-hour personal token and a
// refresh token, which it trades for new ones (grant_type refresh_token).

// DeviceCodePath is the device authorization endpoint's path.
const DeviceCodePath = "/oauth/device/code"

const (
	deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"
	// deviceClient is the only client: Hagane's own CLI.
	deviceClient = "hags"

	deviceCodeLife = 15 * time.Minute
	devicePoll     = 5 * time.Second
	// deviceAccessLife is an access token's life; deviceRefreshLife how
	// long a device stays signed in unused; deviceMaxLife how long at
	// most, as a personal token.
	deviceAccessLife  = 8 * time.Hour
	deviceRefreshLife = 90 * 24 * time.Hour
	deviceMaxLife     = userTokenMax
)

// userCodeLetters are RFC 8628 §6.1's: no vowels, so no words, and
// nothing that reads as a digit.
const userCodeLetters = "BCDFGHJKLMNPQRSTVWXZ"

func newUserCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	for i := range b {
		// 256 % 20 = 16: the first 16 letters are a shade likelier, which
		// costs well under a bit of the code's 34.
		b[i] = userCodeLetters[int(b[i])%len(userCodeLetters)]
	}
	return string(b), nil
}

// normalUserCode is a code as typed: either case, with or without its
// hyphen or spaces.
func normalUserCode(s string) string {
	return strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(s))
}

func shownUserCode(c string) string { return c[:4] + "-" + c[4:] }

func interval(d time.Duration) pgtype.Interval {
	return pgtype.Interval{Microseconds: d.Microseconds(), Valid: true}
}

// oauthForm checks a token-endpoint style request: POST, a form, writable.
// False when it has answered.
func (s *Server) oauthForm(w http.ResponseWriter, r *http.Request) bool {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		oauthError(w, http.StatusMethodNotAllowed, "invalid_request", "POST a form.")
		return false
	}
	if st := s.maintenanceState(); !st.Writable() {
		w.Header().Set("Retry-After", retryAfterSeconds(st, s.now()))
		oauthError(w, http.StatusServiceUnavailable, "temporarily_unavailable", st.Message())
		return false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
	if ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";"); strings.TrimSpace(ct) != "application/x-www-form-urlencoded" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "The request must be a form (application/x-www-form-urlencoded).")
		return false
	}
	if err := r.ParseForm(); err != nil {
		oauthError(w, http.StatusBadRequest, "invalid_request", "The form can't be read.")
		return false
	}
	return true
}

func writeOAuth(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// DeviceCode is POST /oauth/device/code (RFC 8628 §3.1): client_id=hags,
// scope (space-separated, optional: none is everything the person may),
// and device_name, the host's name, which the person is shown.
func (s *Server) DeviceCode() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.oauthForm(w, r) || !s.takeGrantBudget(w, r, "") {
			return
		}
		form := r.PostForm
		if form.Get("client_id") != deviceClient {
			oauthError(w, http.StatusBadRequest, "invalid_client", "The only client is "+deviceClient+".")
			return
		}
		var scopes []string
		for _, sc := range strings.Fields(form.Get("scope")) {
			if _, ok := specmeta.Scopes[sc]; !ok {
				oauthError(w, http.StatusBadRequest, "invalid_scope", "There is no scope "+sc+".")
				return
			}
			if !slices.Contains(scopes, sc) {
				scopes = append(scopes, sc)
			}
		}
		name := strings.TrimSpace(form.Get("device_name"))
		if len(name) > 100 {
			name = name[:100]
		}
		dc, err := newTokenSecret("device")
		if err != nil {
			oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
			return
		}
		now := s.now()
		var code string
		err = s.callerTx(r, nil, nil, func(ctx context.Context, qs *db.Queries) error {
			for range 5 {
				if code, err = newUserCode(); err != nil {
					return err
				}
				ok, err := qs.DeviceStart(ctx, db.DeviceStartParams{DeviceCodeHash: hashSecret(dc), UserCode: code, ClientID: deviceClient,
					DeviceName: name, Scopes: scopes, SourceIp: sourceIP(r), UserAgent: r.UserAgent(),
					ExpiresAt: now.Add(deviceCodeLife), At: now})
				if err != nil || ok {
					return err
				}
			}
			code = ""
			return nil
		})
		if err != nil || code == "" {
			slog.Error("device: starting a sign-in", "err", err)
			oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
			return
		}
		verify := s.baseURL + "/device"
		writeOAuth(w, map[string]any{"device_code": dc, "user_code": shownUserCode(code), "verification_uri": verify,
			"verification_uri_complete": verify + "?code=" + shownUserCode(code),
			"expires_in":                int(deviceCodeLife / time.Second), "interval": int(devicePoll / time.Second)})
	})
}

// tokenAnswer is a token response: an access token and a refresh token.
// device_id, Hagane's own, is the device in /user/devices.
func tokenAnswer(access, refresh string, device uuid.UUID) map[string]any {
	return map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(deviceAccessLife / time.Second),
		"refresh_token": refresh, "refresh_token_expires_in": int(deviceRefreshLife / time.Second), "device_id": device.String()}
}

// deviceToken answers grant_type device_code: hags polling.
func (s *Server) deviceToken(w http.ResponseWriter, r *http.Request) {
	form := r.PostForm
	if form.Get("client_id") != deviceClient {
		oauthError(w, http.StatusBadRequest, "invalid_client", "The only client is "+deviceClient+".")
		return
	}
	dc := form.Get("device_code")
	if dc == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "device_code is required.")
		return
	}
	access, err1 := newTokenSecret("user")
	refresh, err2 := newTokenSecret("refresh")
	if err1 != nil || err2 != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
		return
	}
	now := s.now()
	var row db.DevicePollRow
	err := s.callerTx(r, nil, nil, func(ctx context.Context, qs *db.Queries) error {
		var err error
		row, err = qs.DevicePoll(ctx, db.DevicePollParams{DeviceCodeHash: hashSecret(dc), AccessHash: hashSecret(access),
			RefreshHash: hashSecret(refresh), AccessExpires: now.Add(deviceAccessLife), RefreshLife: interval(deviceRefreshLife),
			MaxLife: interval(deviceMaxLife), PollInterval: interval(devicePoll - time.Second), At: now})
		return err
	})
	if err != nil {
		slog.Error("device: polling", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
		return
	}
	switch row.State {
	case "issued":
		writeOAuth(w, tokenAnswer(access, refresh, row.GrantID))
	case "pending":
		oauthError(w, http.StatusBadRequest, "authorization_pending", "Waiting for you to approve the code in a browser.")
	case "slow_down":
		oauthError(w, http.StatusBadRequest, "slow_down", "Poll at most every 5 seconds.")
	case "denied":
		oauthError(w, http.StatusBadRequest, "access_denied", "The sign-in was refused.")
	case "expired":
		oauthError(w, http.StatusBadRequest, "expired_token", "The code expired: start again.")
	default:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "That device code isn't one Hagane is waiting on.")
	}
}

// refreshToken answers grant_type refresh_token: a device renewing.
func (s *Server) refreshToken(w http.ResponseWriter, r *http.Request) {
	form := r.PostForm
	if form.Get("client_id") != deviceClient {
		oauthError(w, http.StatusBadRequest, "invalid_client", "The only client is "+deviceClient+".")
		return
	}
	old := form.Get("refresh_token")
	if old == "" {
		oauthError(w, http.StatusBadRequest, "invalid_request", "refresh_token is required.")
		return
	}
	access, err1 := newTokenSecret("user")
	refresh, err2 := newTokenSecret("refresh")
	if err1 != nil || err2 != nil {
		oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
		return
	}
	now := s.now()
	var row db.DeviceRefreshRow
	err := s.callerTx(r, nil, nil, func(ctx context.Context, qs *db.Queries) error {
		var err error
		row, err = qs.DeviceRefresh(ctx, db.DeviceRefreshParams{RefreshTokenHash: hashSecret(old), AccessHash: hashSecret(access),
			RefreshHash: hashSecret(refresh), AccessExpires: now.Add(deviceAccessLife), RefreshLife: interval(deviceRefreshLife),
			MaxLife: interval(deviceMaxLife), At: now})
		return err
	})
	if err != nil {
		slog.Error("device: refreshing", "err", err)
		oauthError(w, http.StatusInternalServerError, "server_error", "Try again.")
		return
	}
	switch row.Problem {
	case "":
		writeOAuth(w, tokenAnswer(access, refresh, row.GrantID))
	case "reused":
		slog.Warn("device: a refresh token was used twice; the device is signed out", "device", row.GrantID, "principal", row.PrincipalID)
		oauthError(w, http.StatusBadRequest, "invalid_grant", "That refresh token was used already, so this device is signed out: sign in again.")
	case "expired":
		oauthError(w, http.StatusBadRequest, "invalid_grant", "This device's sign-in expired: sign in again.")
	case "frozen":
		oauthError(w, http.StatusBadRequest, "invalid_grant", "This device's token is frozen by a security finding.")
	default:
		oauthError(w, http.StatusBadRequest, "invalid_grant", "That refresh token doesn't work: sign in again.")
	}
}

// --- the person's side (/api/ui and /api/v1) ---

func (s *Server) pendingDevice(ctx context.Context, code string) (db.DevicePendingRow, error) {
	rows, err := q(ctx).DevicePending(ctx, db.DevicePendingParams{UserCode: normalUserCode(code), At: s.now()})
	if err != nil {
		return db.DevicePendingRow{}, internalError(err)
	}
	if len(rows) == 0 {
		return db.DevicePendingRow{}, problem(http.StatusNotFound, "not_found",
			"No device is waiting with that code. Codes last 15 minutes: run 'hags auth login' again.")
	}
	return rows[0], nil
}

func (s *Server) GetDeviceAuthorization(ctx context.Context, req api.GetDeviceAuthorizationRequestObject) (api.GetDeviceAuthorizationResponseObject, error) {
	if _, err := userHome(ctx); err != nil {
		return nil, err
	}
	g, err := s.pendingDevice(ctx, req.UserCode)
	if err != nil {
		return nil, err
	}
	scopes := g.Scopes
	if scopes == nil {
		scopes = []string{}
	}
	return api.GetDeviceAuthorization200JSONResponse{Id: g.ID, Client: api.DeviceAuthorizationClient(g.ClientID), DeviceName: g.DeviceName,
		Scopes: scopes, SourceIp: g.SourceIp, UserAgent: g.UserAgent, CreatedAt: g.CreatedAt, ExpiresAt: g.ExpiresAt}, nil
}

func (s *Server) ApproveDeviceAuthorization(ctx context.Context, req api.ApproveDeviceAuthorizationRequestObject) (api.ApproveDeviceAuthorizationResponseObject, error) {
	h, err := userHome(ctx)
	if err != nil {
		return nil, err
	}
	g, err := s.pendingDevice(ctx, req.UserCode)
	if err != nil {
		return nil, err
	}
	perms, _, err := narrowToken(ctx, h, g.Scopes, nil)
	if err != nil {
		return nil, err
	}
	if err := meetsTokenPolicy(ctx, h, "user", deviceAccessLife, perms); err != nil {
		return nil, err
	}
	ok, err := q(ctx).DeviceDecide(ctx, db.DeviceDecideParams{ID: g.ID, Approve: true, Permissions: perms, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only a signed-in session lets a device sign in.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"device_id": g.ID.String(), "client": g.ClientID, "device_name": g.DeviceName,
		"device_ip": g.SourceIp, "permissions": perms}
	return api.ApproveDeviceAuthorization204Response{}, nil
}

func (s *Server) DenyDeviceAuthorization(ctx context.Context, req api.DenyDeviceAuthorizationRequestObject) (api.DenyDeviceAuthorizationResponseObject, error) {
	if _, err := userHome(ctx); err != nil {
		return nil, err
	}
	g, err := s.pendingDevice(ctx, req.UserCode)
	if err != nil {
		return nil, err
	}
	ok, err := q(ctx).DeviceDecide(ctx, db.DeviceDecideParams{ID: g.ID, Approve: false, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only a signed-in session decides on a device.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"device_id": g.ID.String(), "device_name": g.DeviceName, "device_ip": g.SourceIp}
	return api.DenyDeviceAuthorization204Response{}, nil
}

func (s *Server) ListUserDevices(ctx context.Context, _ api.ListUserDevicesRequestObject) (api.ListUserDevicesResponseObject, error) {
	if _, err := userHome(ctx); err != nil {
		return nil, err
	}
	rows, err := q(ctx).UserDevices(ctx, uuid.MustParse(principalFrom(ctx).ID))
	if err != nil {
		return nil, internalError(err)
	}
	epoch := time.Unix(0, 0)
	set := func(t time.Time) time.Time {
		if t.Equal(epoch) {
			return time.Time{}
		}
		return t
	}
	out := api.UserDeviceList{Items: []api.UserDevice{}}
	for _, r := range rows {
		d := api.UserDevice{Id: r.ID, Client: api.UserDeviceClient(r.ClientID), DeviceName: r.DeviceName, Permissions: r.Permissions,
			SourceIp: r.SourceIp, UserAgent: r.UserAgent, SignedInAt: r.SignedInAt, RenewedAt: set(r.RefreshedAt),
			LastUsedAt: set(r.LastUsedAt), ExpiresAt: set(r.ExpiresAt), State: api.UserDeviceStateSignedIn}
		if d.Permissions == nil {
			d.Permissions = []string{}
		}
		if r.State == "revoked" {
			d.State, d.RevokedAt, d.RevokedBecause = api.UserDeviceStateRevoked, set(r.RevokedAt), api.UserDeviceRevokedBecause(r.RevokeReason)
			d.ExpiresAt = time.Time{}
		}
		out.Items = append(out.Items, d)
	}
	return api.ListUserDevices200JSONResponse(out), nil
}

func (s *Server) RevokeUserDevice(ctx context.Context, req api.RevokeUserDeviceRequestObject) (api.RevokeUserDeviceResponseObject, error) {
	if _, err := userHome(ctx); err != nil {
		return nil, err
	}
	ok, err := q(ctx).DeviceRevoke(ctx, db.DeviceRevokeParams{ID: req.DeviceId, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if !ok {
		return nil, problem(http.StatusNotFound, "not_found", "You have no device signed in with that id.")
	}
	st := stateFrom(ctx)
	st.resource = "principal:" + principalFrom(ctx).ID
	st.detail = map[string]any{"device_id": req.DeviceId.String()}
	return api.RevokeUserDevice204Response{}, nil
}
