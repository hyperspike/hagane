package licence

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/hyperspike/hagane/internal/store/db"
)

// Install verifies raw against keys and installs it, as by (who, or
// HAGANE_LICENCE_FILE). It answers installed, same (already installed)
// or older (a licence issued after it is installed; force replaces it).
func Install(ctx context.Context, q *db.Queries, raw []byte, keys Keyring, by string, force bool, now time.Time) (string, *Licence, error) {
	l, err := Parse(raw, keys)
	if err != nil {
		return "", nil, err
	}
	res, err := q.LicenceInstall(ctx, db.LicenceInstallParams{Raw: l.Raw, ID: l.ID, Customer: l.Customer, Issued: l.Issued,
		Starts: l.Starts, Expires: l.Expires, Seats: int32(l.Seats), InstalledBy: by, Now: now, Force: force})
	if err != nil {
		return "", nil, fmt.Errorf("install the licence: %w", err)
	}
	return res, l, nil
}

// Installed is the cell's licence as the database holds it, judged.
type Installed struct {
	Status
	InstalledAt time.Time
	InstalledBy string
	SeatsUsed   int
	// TrialStarted and SeenUntil are what it was judged from, with the
	// licence, so it can be judged again at another time.
	TrialStarted, SeenUntil time.Time
	// Tampered says a licence is installed that doesn't verify here: its
	// row was edited, or its key was retired. It counts as none.
	Tampered bool
}

// Load reads the cell's licence and judges it at now. The row's raw file
// is verified again: the database is trusted to keep it, not to vouch
// for it (docs/design/shipping.md, decision 10).
func Load(ctx context.Context, q *db.Queries, keys Keyring, now time.Time) (Installed, error) {
	row, err := q.Licence(ctx)
	if err != nil {
		return Installed{}, fmt.Errorf("read the licence: %w", err)
	}
	var l *Licence
	tampered := false
	if row.Raw != "" {
		if l, err = Parse([]byte(row.Raw), keys); err != nil || l.Seats != int(row.Seats) {
			slog.Warn("licence: the installed licence doesn't verify, or its row was changed, so it counts as none", "err", err)
			l, tampered = nil, true
		}
	}
	return Installed{Status: Judge(l, row.TrialStarted, row.SeenUntil, now), InstalledAt: row.InstalledAt,
		InstalledBy: row.InstalledBy, SeatsUsed: int(row.SeatsUsed), Tampered: tampered,
		TrialStarted: row.TrialStarted, SeenUntil: row.SeenUntil}, nil
}
