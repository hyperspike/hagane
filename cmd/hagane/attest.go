package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/attest"
	"github.com/hyperspike/hagane/internal/attest/attestkey"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Signed attestations' key (docs/design/attestations.md §2).

// attestKeyring is the keys, from HAGANE_ATTEST_KEY's file or the
// database (sealed by seal), made ready.
func attestKeyring(ctx context.Context, seal secrets.Sealer, pool *pgxpool.Pool) (*attestkey.Keyring, error) {
	var file *ecdsa.PrivateKey
	if p := os.Getenv("HAGANE_ATTEST_KEY"); p != "" {
		var err error
		if file, err = attest.LoadFile(p); err != nil {
			return nil, fmt.Errorf("HAGANE_ATTEST_KEY: %w", err)
		}
	}
	k, err := attestkey.NewKeyring(db.New(pool), seal, file, nil)
	if err != nil {
		return nil, err
	}
	if err := k.Init(ctx); err != nil {
		return nil, fmt.Errorf("attestation keys: %w", err)
	}
	slog.Info("attestations", "key", k.Source(), "signing", k.SigningID(ctx))
	return k, nil
}

const attestUsage = "usage: hagane attest-key generate <file> | public | list | rotate | revoke <key id>"

// attestKeyCmd is hagane attest-key.
func attestKeyCmd(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(attestUsage)
	}
	if args[0] == "generate" {
		if len(args) != 2 {
			return errors.New("usage: hagane attest-key generate <file>")
		}
		k, err := attest.GenerateFile(args[1])
		if err != nil {
			return err
		}
		id, _ := attest.KeyID(&k.PublicKey)
		_, _ = fmt.Fprintf(out, "wrote %s (key %s); set HAGANE_ATTEST_KEY=%s\n", args[1], id, args[1])
		return nil
	}
	pool, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	seal, err := secrets.FromEnv()
	if err != nil {
		return err
	}
	k, err := attestKeyring(ctx, seal, pool)
	if err != nil {
		return err
	}
	q := db.New(pool)
	switch {
	case args[0] == "public" && len(args) == 1:
		s, err := k.Signer(ctx)
		if err != nil {
			return err
		}
		keys, err := attestkey.Published(ctx, q)
		if err != nil {
			return err
		}
		for _, p := range keys {
			if p.ID == s.KeyID() {
				_, err = io.WriteString(out, p.PEM())
				return err
			}
		}
		return errors.New("the signing key isn't published: was it revoked?")
	case args[0] == "list" && len(args) == 1:
		keys, err := attestkey.Published(ctx, q)
		if err != nil {
			return err
		}
		signing := k.SigningID(ctx)
		for _, p := range keys {
			state := "retired"
			switch {
			case p.ID == signing:
				state = "signs"
			case p.RetiredAt.IsZero():
				state = "published"
			}
			_, _ = fmt.Fprintf(out, "%s  %-8s %-9s created %s\n", p.ID, p.Source, state, p.CreatedAt.UTC().Format(time.RFC3339))
		}
		return nil
	case args[0] == "rotate" && len(args) == 1:
		id, err := k.Rotate(ctx)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(out, "key %s signs from now on (each server within a minute); the old ones stay published\n", id)
		return nil
	case args[0] == "revoke" && len(args) == 2:
		ok, err := k.Revoke(ctx, args[1])
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("no published key %s", args[1])
		}
		_, _ = fmt.Fprintf(out, "key %s is revoked: no longer published, and what it signed no longer verifies here\n", args[1])
		return nil
	}
	return errors.New(attestUsage)
}
