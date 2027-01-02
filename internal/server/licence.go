package server

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/metrics"
)

// LicenceOptions say how the licence is checked (docs/design/shipping.md, §3).
type LicenceOptions struct {
	// Keys verify licence files; nil is Hyperspike's (licence.Keys). Only
	// tests pass others.
	Keys licence.Keyring
	// File is HAGANE_LICENCE_FILE: a licence installed from it at start
	// and every hour, so a Secret can be rotated in place.
	File string
	// Enforce is HAGANE_LICENCE_ENFORCE: the cell enforces its licence (a
	// trial, seats, read-only past expiry). Off by default: Hagane is open
	// source, and with it off nothing is limited.
	Enforce bool
}

// licenceCache is the licence as this process last judged it.
type licenceCache struct {
	opt  LicenceOptions
	mu   sync.Mutex
	read time.Time
	cur  licence.Installed
}

// licenceFresh is how long a process trusts what it last read: an
// installed licence is seen everywhere within it.
const licenceFresh = time.Minute

// Licence is the cell's licence, judged now; read at most every minute.
func (s *Server) Licence(ctx context.Context) (licence.Installed, error) {
	now := s.now()
	s.lic.mu.Lock()
	defer s.lic.mu.Unlock()
	if !s.lic.read.IsZero() && now.Sub(s.lic.read) < licenceFresh && now.After(s.lic.read) {
		// Judged again, so a state changes on time between reads.
		cur := s.lic.cur
		cur.Status = licence.JudgeAt(cur.Enforced, cur.Licence, cur.TrialStarted, cur.SeenUntil, now)
		return cur, nil
	}
	cur, err := licence.Load(ctx, s.store.Queries(), s.lic.opt.Keys, now)
	if err != nil {
		return licence.Installed{}, err
	}
	s.lic.read, s.lic.cur = now, cur
	return cur, nil
}

// RunLicence keeps the licence: every hour it raises the time the cell
// has seen, installs HAGANE_LICENCE_FILE when it's set, judges the
// licence again, sets the metrics and warns in the log when owners should
// act.
func (s *Server) RunLicence(ctx context.Context, every time.Duration) {
	for {
		if err := metrics.Run(ctx, "licence", s.licenceOnce); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("licence", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}

func (s *Server) licenceOnce(ctx context.Context) error {
	now := s.now()
	if _, err := s.store.Queries().LicenceSeen(ctx, now); err != nil {
		return err
	}
	if was, err := licence.Enforce(ctx, s.store.Queries(), s.lic.opt.Enforce, now); err != nil {
		return err
	} else if was != s.lic.opt.Enforce {
		slog.Info("licence: enforcement changed by HAGANE_LICENCE_ENFORCE", "enforced", s.lic.opt.Enforce)
	}
	if f := s.lic.opt.File; f != "" {
		raw, err := os.ReadFile(f) // #nosec G304 -- f is HAGANE_LICENCE_FILE, the operator's own setting
		if err != nil {
			slog.Error("licence: HAGANE_LICENCE_FILE", "err", err)
		} else if res, l, err := licence.Install(ctx, s.store.Queries(), raw, s.lic.opt.Keys, "HAGANE_LICENCE_FILE", false, now); err != nil {
			slog.Error("licence: HAGANE_LICENCE_FILE", "err", err)
		} else if res == "older" {
			slog.Warn("licence: HAGANE_LICENCE_FILE is older than the licence installed, so it wasn't installed", "file", l.ID)
		} else if res == "installed" {
			slog.Info("licence: installed from HAGANE_LICENCE_FILE", "customer", l.Customer, "seats", l.Seats, "expires", l.Expires)
		}
	}
	s.lic.mu.Lock()
	s.lic.read = time.Time{}
	s.lic.mu.Unlock()
	cur, err := s.Licence(ctx)
	if err != nil {
		return err
	}
	metrics.Licence(string(cur.State), cur.Ends, cur.Seats, cur.SeatsUsed)
	switch {
	case cur.Tampered:
		slog.Error("licence: the installed licence doesn't verify; install it again with hagane licence install")
	case cur.State != licence.StateValid && cur.State != licence.StateOff:
		slog.Warn("licence: "+cur.Reason, "state", cur.State)
	}
	return nil
}

func (s *Server) GetLicence(ctx context.Context, req api.GetLicenceRequestObject) (api.GetLicenceResponseObject, error) {
	if _, err := enterpriseID(ctx, req.Enterprise); err != nil {
		return nil, err
	}
	cur, err := s.Licence(ctx)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetLicence200JSONResponse(licenceOut(cur)), nil
}

func licenceOut(cur licence.Installed) api.Licence {
	out := api.Licence{State: api.LicenceState(cur.State), ReadOnly: cur.ReadOnly, Reason: cur.Reason,
		Seats: cur.Seats, SeatsUsed: cur.SeatsUsed, Tampered: cur.Tampered}
	if !cur.Ends.IsZero() {
		out.Ends = cur.Ends
	}
	if l := cur.Licence; l != nil {
		out.Customer, out.Notes = l.Customer, l.Notes
		out.Starts, out.Expires = l.Starts, l.Expires
		out.InstalledAt, out.InstalledBy = cur.InstalledAt, cur.InstalledBy
	}
	return out
}
