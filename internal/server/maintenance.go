package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/version"
)

// The maintenance mode (docs/design/maintenance-and-upgrades.md, part 1),
// as the server applies it. The API refuses writes in txMiddleware; git
// pushes are refused by authz; the other surfaces (LFS, the registry,
// SCIM, runners, sign-in) ask refuseInMaintenance or writable themselves;
// workers pause in metrics.Run (maintenance.Gate). Under all of them, the
// store's pool is read-only while the mode is (store.OpenGated).

// maintenanceState is the mode in force.
func (s *Server) maintenanceState() maintenance.State { return s.maint.State() }

// writable is whether the database may be written at all: not read-only,
// or read-only with the database kept (an expired licence). Draining still
// writes what work already started reports.
func (s *Server) writable() bool {
	st := s.maintenanceState()
	return st.Mode != maintenance.ReadOnly || st.KeepDatabase
}

// acceptingWrites is whether people's and agents' writes, and new work,
// may start: the mode is off.
func (s *Server) acceptingWrites() bool { return s.maintenanceState().Writable() }

// refuseInMaintenance is the 503 for a write while the mode isn't off, or
// nil. exempt is the operation's x-maintenance: a write it names the
// state exempts goes through.
func (s *Server) refuseInMaintenance(exempt ...string) *Problem {
	st := s.maintenanceState()
	if st.Writable() || len(exempt) > 0 && st.Exempts(exempt[0]) {
		return nil
	}
	return maintenanceProblem(st, s.now())
}

// maintenanceProblem is 503 maintenance, with Retry-After.
func maintenanceProblem(st maintenance.State, now time.Time) *Problem {
	p := problem(http.StatusServiceUnavailable, "maintenance", st.Message())
	p.Header = http.Header{"Retry-After": {retryAfterSeconds(st, now)}}
	return p
}

func retryAfterSeconds(st maintenance.State, now time.Time) string {
	return strconv.Itoa(int(st.RetryAfter(now).Seconds()))
}

// dbRefused is the 503 for a write Postgres refused as read-only (25006),
// which also tells the watcher; nil for any other error.
func (s *Server) dbRefused(err error) *Problem {
	if !s.maint.Refused(err) {
		return nil
	}
	st := s.maintenanceState()
	if st.Writable() { // no watcher: say so anyway
		st = maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromDatabase}
	}
	return maintenanceProblem(st, s.now())
}

// MaintenanceHeader marks every response while the mode isn't off with
// Hagane-Maintenance: draining or read-only, which the SPA shows as a
// banner.
func (s *Server) MaintenanceHeader(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st := s.maintenanceState(); !st.Writable() {
			w.Header().Set("Hagane-Maintenance", st.Mode.String())
		}
		next.ServeHTTP(w, r)
	})
}

// writeMaintenance writes the 503 for a surface outside the API, as plain
// text or as JSON.
func (s *Server) writeMaintenance(w http.ResponseWriter, asJSON bool) {
	st := s.maintenanceState()
	if st.Writable() {
		st = maintenance.State{Mode: maintenance.ReadOnly, Source: maintenance.FromDatabase}
	}
	w.Header().Set("Retry-After", retryAfterSeconds(st, s.now()))
	if asJSON {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"message": st.Message(), "code": "maintenance"})
		return
	}
	http.Error(w, st.Message(), http.StatusServiceUnavailable)
}

// Maintenance is the server's maintenance mode, for the surfaces serve
// builds beside it (authz).
func (s *Server) Maintenance() *maintenance.Watcher { return s.maint }

// GetMeta is GET /meta: the version and the maintenance mode, for anyone.
func (s *Server) GetMeta(_ context.Context, _ api.GetMetaRequestObject) (api.GetMetaResponseObject, error) {
	st := s.maintenanceState()
	return api.GetMeta200JSONResponse{Version: version.String(), Maintenance: api.Maintenance{
		Mode: api.MaintenanceMode(st.Mode.String()), Source: api.MaintenanceSource(st.Source), Reason: st.Reason,
		StartedAt: st.StartedAt, DrainUntil: st.DrainUntil, Until: st.Until,
	}}, nil
}
