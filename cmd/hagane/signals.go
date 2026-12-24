package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/hyperspike/hagane/internal/geoip"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store"
)

// Security signals live in a database of their own (docs/design/
// security-signals.md §2.4): by default hagane_signals, beside Hagane's
// database on the same server. HAGANE_SIGNALS_DATABASE_URL (as hagane_app)
// and HAGANE_SIGNALS_MIGRATE_DATABASE_URL (as its owner) name another;
// HAGANE_SIGNALS=off records none.

const signalsDatabase = "hagane_signals"

// signalsDSN is the signals database's DSN: env's, or base's with the
// database renamed. "" when signals are off.
func signalsDSN(env, base string) (string, error) {
	if os.Getenv("HAGANE_SIGNALS") == "off" {
		return "", nil
	}
	if v := os.Getenv(env); v != "" {
		return v, nil
	}
	if base == "" {
		return "", nil
	}
	cfg, err := pgx.ParseConfig(base)
	if err != nil {
		return "", err
	}
	if cfg.Database == signalsDatabase {
		return "", fmt.Errorf("%s names %s, Hagane's database can't be the signals database", env, signalsDatabase)
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" {
		// A key=value DSN.
		return base + " dbname=" + signalsDatabase, nil
	}
	u.Path = "/" + signalsDatabase
	return u.String(), nil
}

// migrateSignals applies the signals database's migrations, creating the
// database first when it's the default one and missing (if the migrator
// may create databases; if not, it says what to do).
func migrateSignals(ctx context.Context) error {
	dsn, err := signalsDSN("HAGANE_SIGNALS_MIGRATE_DATABASE_URL", os.Getenv("HAGANE_MIGRATE_DATABASE_URL"))
	if err != nil || dsn == "" {
		return err
	}
	_, err = signals.Migrate(ctx, dsn)
	if missingDatabase(err) && os.Getenv("HAGANE_SIGNALS_MIGRATE_DATABASE_URL") == "" {
		if cerr := createSignalsDatabase(ctx, os.Getenv("HAGANE_MIGRATE_DATABASE_URL")); cerr != nil {
			return fmt.Errorf("the signals database %s doesn't exist and couldn't be made (%w); create it, owned by the migrator, "+
				"or set HAGANE_SIGNALS=off", signalsDatabase, cerr)
		}
		_, err = signals.Migrate(ctx, dsn)
	}
	if err != nil {
		return fmt.Errorf("signals database: %w", err)
	}
	slog.Info("migrated the signals database")
	return nil
}

func missingDatabase(err error) bool {
	var pe *pgconn.PgError
	return errors.As(err, &pe) && pe.Code == "3D000"
}

func createSignalsDatabase(ctx context.Context, base string) error {
	c, err := pgx.Connect(ctx, base)
	if err != nil {
		return err
	}
	defer func() { _ = c.Close(ctx) }()
	_, err = c.Exec(ctx, "CREATE DATABASE "+signalsDatabase)
	return err
}

// openSignals connects to the signals database as hagane_app. Without one
// (off, or not there yet) it serves without signals, and says so: nothing
// is recorded until it exists.
func openSignals(ctx context.Context, appDSN string) (*signals.Store, func(), error) {
	dsn, err := signalsDSN("HAGANE_SIGNALS_DATABASE_URL", appDSN)
	if err != nil {
		return nil, nil, err
	}
	if dsn == "" {
		slog.Warn("security signals are off (HAGANE_SIGNALS=off): no clones, fetches or downloads are recorded")
		return nil, func() {}, nil
	}
	pool, err := store.Open(ctx, dsn)
	if err == nil {
		err = pool.Ping(ctx)
	}
	if err != nil {
		if pool != nil {
			pool.Close()
		}
		if missingDatabase(err) {
			slog.Error("the signals database doesn't exist: run hagane migrate; no security signals are recorded until it does",
				"database", signalsDatabase)
			return nil, func() {}, nil
		}
		return nil, nil, fmt.Errorf("signals database: %w", err)
	}
	return &signals.Store{Pool: pool}, pool.Close, nil
}

// openGeo opens the ASN and geo databases HAGANE_ASN_DB and HAGANE_GEO_DB
// name, with HAGANE_ASN_TAGS and HAGANE_TOR_EXITS (security-signals.md
// §3.2). With none, signals carry no network; without signals, none is
// opened.
func openGeo(sigs *signals.Store) (*geoip.Resolver, error) {
	cfg := geoip.ConfigFromEnv()
	if sigs == nil || cfg.ASN == "" && cfg.Geo == "" && cfg.Tags == "" && cfg.TorExits == "" {
		if sigs != nil {
			slog.Info("signals: no ASN database (HAGANE_ASN_DB): signals carry addresses, not networks")
		}
		return nil, nil
	}
	return geoip.Open(cfg)
}
