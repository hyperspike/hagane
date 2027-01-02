package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/hyperspike/hagane/internal/licence"
	"github.com/hyperspike/hagane/internal/store/db"
)

// licenceCmd installs the cell's licence and says where it stands
// (docs/design/shipping.md, decision 9):
//
//	hagane licence install <file|-> [--force]   verify and install a licence
//	hagane licence status [--json]              the state, seats and expiry
func licenceCmd(ctx context.Context, args []string, out io.Writer) error {
	usage := errors.New("usage: hagane licence install <file|-> [--force] | status [--json]")
	if len(args) == 0 {
		return usage
	}
	pool, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	q, now := db.New(pool), time.Now()
	switch args[0] {
	case "install":
		var file string
		force := false
		for _, a := range args[1:] {
			switch {
			case a == "--force":
				force = true
			case file == "":
				file = a
			default:
				return usage
			}
		}
		if file == "" {
			return usage
		}
		var raw []byte
		if file == "-" {
			raw, err = io.ReadAll(os.Stdin)
		} else {
			raw, err = os.ReadFile(file) // #nosec G304 G703 -- the licence file the operator names on the command line
		}
		if err != nil {
			return err
		}
		who := "operator"
		if u := os.Getenv("USER"); u != "" {
			who = u
		}
		res, l, err := licence.Install(ctx, q, raw, licence.Keys, who, force, now)
		if err != nil {
			return err
		}
		switch res {
		case "older":
			return fmt.Errorf("a licence issued after this one (%s) is installed; --force replaces it", l.Issued.Format(time.DateOnly))
		case "same":
			_, err = fmt.Fprintln(out, "already installed")
			return err
		}
		_, err = fmt.Fprintf(out, "installed: %s, %d seats, %s to %s\n", l.Customer, l.Seats,
			l.Starts.Format(time.DateOnly), l.Expires.Format(time.DateOnly))
		return err
	case "status":
		cur, err := licence.Load(ctx, q, licence.Keys, now)
		if err != nil {
			return err
		}
		if len(args) > 1 && args[1] == "--json" {
			v := map[string]any{"state": cur.State, "read_only": cur.ReadOnly, "reason": cur.Reason, "seats": cur.Seats,
				"seats_used": cur.SeatsUsed, "tampered": cur.Tampered, "enforced": cur.Enforced}
			if !cur.Ends.IsZero() {
				v["ends"] = cur.Ends
			}
			if l := cur.Licence; l != nil {
				v["customer"], v["id"], v["starts"], v["expires"] = l.Customer, l.ID, l.Starts, l.Expires
			}
			e := json.NewEncoder(out)
			e.SetIndent("", "  ")
			return e.Encode(v)
		}
		fmt.Fprintf(out, "state: %s\n", cur.State)
		if !cur.Enforced {
			fmt.Fprintln(out, "enforcement: off (set HAGANE_LICENCE_ENFORCE=1 to turn it on)")
		}
		if l := cur.Licence; l != nil {
			fmt.Fprintf(out, "licence: %s (%s), %s to %s\n", l.Customer, l.ID, l.Starts.Format(time.DateOnly), l.Expires.Format(time.DateOnly))
		}
		if cur.Seats > 0 {
			fmt.Fprintf(out, "seats: %d of %d used\n", cur.SeatsUsed, cur.Seats)
		} else {
			fmt.Fprintf(out, "seats: %d used, no limit\n", cur.SeatsUsed)
		}
		if !cur.Ends.IsZero() {
			fmt.Fprintf(out, "until: %s\n", cur.Ends.UTC().Format(time.DateOnly))
		}
		if cur.Tampered {
			fmt.Fprintln(out, "warning: the installed licence doesn't verify; install it again")
		}
		if cur.Reason != "" {
			fmt.Fprintln(out, cur.Reason)
		}
		return nil
	}
	return usage
}
