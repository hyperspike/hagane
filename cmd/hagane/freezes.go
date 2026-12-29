package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/store"
)

const freezesUsage = "usage: hagane freezes list <enterprise> [--json] | hagane freezes thaw <enterprise> <login> " +
	"[--credential <id>] [--org <org>] [--dismiss] [--note <text>]"

// freezesCmd lists an enterprise's freezes, or thaws one, as the
// operator (security-signals.md §5.2): for when no owner can, as their
// own are frozen or their IdP is down. It connects as the schema owner
// (HAGANE_MIGRATE_DATABASE_URL), and a thaw is audited as security.unfrozen.
func freezesCmd(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(freezesUsage)
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return runFreezes(ctx, pool, args, out)
}

func runFreezes(ctx context.Context, pool *pgxpool.Pool, args []string, out io.Writer) error {
	switch args[0] {
	case "list":
		fs := flag.NewFlagSet("hagane freezes list", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "print JSON lines")
		ent, err := parseInterspersed(fs, args[1:], 1)
		if err != nil {
			return err
		}
		fz, err := store.ListFreezes(ctx, pool, ent[0])
		if err != nil {
			return err
		}
		if *asJSON {
			enc := json.NewEncoder(out)
			for _, f := range fz {
				if err := enc.Encode(f); err != nil {
					return err
				}
			}
			return nil
		}
		if len(fz) == 0 {
			_, err := fmt.Fprintf(out, "%s has no freezes\n", ent[0])
			return err
		}
		w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "LOGIN\tWHAT\tCREDENTIAL\tORG\tFROZEN AT\tBY\tREASON")
		for _, f := range fz {
			cred, by := "", f.FrozenBy
			if f.CredentialID != nil {
				cred = f.CredentialID.String()
			}
			if by == "" && f.FindingID != nil {
				by = "finding " + f.FindingID.String()
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", f.Login, f.What, cred, f.Org, f.FrozenAt.UTC().Format(time.RFC3339), by, f.Reason)
		}
		return w.Flush()
	case "thaw":
		fs := flag.NewFlagSet("hagane freezes thaw", flag.ContinueOnError)
		cred := fs.String("credential", "", "thaw this token, session or SSH key of theirs, not the principal")
		org := fs.String("org", "", "thaw their freeze in this org, not the enterprise's")
		dismiss := fs.Bool("dismiss", false, "the finding that froze them was a false positive: dismiss it, rather than resolve it")
		note := fs.String("note", "", "why, kept on the finding and in the audit record")
		pos, err := parseInterspersed(fs, args[1:], 2)
		if err != nil {
			return err
		}
		t := store.Thaw{Enterprise: pos[0], Login: pos[1], Org: *org, Note: *note}
		if *dismiss {
			t.State = "dismissed"
		}
		if *cred != "" {
			id, err := uuid.Parse(*cred)
			if err != nil {
				return fmt.Errorf("--credential %q isn't a credential's id", *cred)
			}
			t.Credential = &id
		}
		res, err := store.ThawFreeze(ctx, pool, t, time.Now().UTC())
		if err != nil {
			return err
		}
		if !res.Changed {
			_, err := fmt.Fprintln(out, "not frozen: nothing to thaw")
			return err
		}
		attrs := []any{"enterprise", t.Enterprise, "login", t.Login}
		if t.Credential != nil {
			attrs = append(attrs, "credential", t.Credential.String())
		}
		if t.Org != "" {
			attrs = append(attrs, "org", t.Org)
		}
		if res.FindingID != nil {
			attrs = append(attrs, "finding", res.FindingID.String(), "finding_state", t.State)
		}
		slog.Info("thawed", attrs...)
		_, err = fmt.Fprintln(out, "thawed")
		return err
	}
	return errors.New(freezesUsage)
}

// parseInterspersed parses fs's flags wherever they are among args, and
// returns the n positional arguments there must be.
func parseInterspersed(fs *flag.FlagSet, args []string, n int) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, fmt.Errorf("%w\n%s", err, freezesUsage)
		}
		if fs.NArg() == 0 {
			break
		}
		pos = append(pos, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(pos) != n {
		return nil, errors.New(freezesUsage)
	}
	return pos, nil
}
