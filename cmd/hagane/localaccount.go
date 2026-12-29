package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/localaccount"
)

// localAccountCmd is `hagane local-account invite <enterprise> <login>
// [--owner] [--out FILE]` and `hagane local-account reset <enterprise>
// <login> [--out FILE]` (docs/design/local-accounts.md §3), as the schema
// owner: the first owner of an install without an identity provider, and
// the last resort for the last owner who lost their passkeys. The link is
// printed, or written to FILE (readable by its owner only), and is shown
// only once.
func localAccountCmd(ctx context.Context, args []string, stdout io.Writer) error {
	usage := errors.New("usage: hagane local-account invite <enterprise> <login> [--owner] [--out FILE] | local-account reset <enterprise> <login> [--out FILE]")
	if len(args) < 3 || (args[0] != "invite" && args[0] != "reset") {
		return usage
	}
	reset := args[0] == "reset"
	fs := flag.NewFlagSet("local-account", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	owner := fs.Bool("owner", false, "make them an owner of the enterprise once they enrol")
	out := fs.String("out", "", "write the link to this file instead of printing it")
	if err := fs.Parse(args[3:]); err != nil || fs.NArg() != 0 || (reset && *owner) {
		return usage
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
	inv, err := localaccount.Invite(ctx, pool, baseURL(listenAddr()), args[1], args[2], *owner, reset, time.Now().UTC())
	if err != nil {
		return err
	}
	what := "invitation"
	if reset {
		what = "reset"
	}
	if *out != "" {
		// The link is a credential until it's used.
		if err := os.WriteFile(*out, []byte(inv.URL+"\n"), 0o600); err != nil {
			return err
		}
		fmt.Fprintf(stdout, "Wrote the %s link for %s to %s; it works once, until %s.\n", what, inv.Login, *out,
			inv.ExpiresAt.Format(time.RFC3339))
		return nil
	}
	fmt.Fprintf(stdout, "The %s link for %s works once, until %s:\n%s\n", what, inv.Login, inv.ExpiresAt.Format(time.RFC3339), inv.URL)
	return nil
}
