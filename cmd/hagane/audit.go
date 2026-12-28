package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/export"
	"github.com/hyperspike/hagane/internal/store/db"
)

// auditCmd is hagane audit verify <dir>: an org export's audit log,
// checked without Hagane (docs/reference/export-format.md); and hagane
// audit shred, the operator's crypto-shred of a person's audit trail
// (docs/design/audit-iceberg-and-shred.md).
func auditCmd(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "shred" {
		return auditShredCmd(ctx, args[1:])
	}
	if len(args) != 2 || args[0] != "verify" {
		return errors.New("usage: hagane audit verify <unpacked export> | hagane audit shred --enterprise <slug> --subject <login or id> --reason <why> [--reference <ticket>]")
	}
	v, err := export.Verify(args[1])
	if err != nil {
		return err
	}
	c := v.Chain
	fmt.Printf("%d records of %s's audit log, through seq %d\n", v.Records, c.Enterprise, c.ThroughSeq)
	fmt.Printf("  each record's hash is of its text and its predecessor's: checked\n")
	fmt.Printf("  %d linked to the record before them in the copy; the rest follow other orgs' records\n", v.Linked)
	if v.Redacted > 0 {
		fmt.Printf("  %d redacted by a shred: checked by their links, and that their text is what the shred left\n", v.Redacted)
	}
	fmt.Printf("  %d anchors on the org's records, matched; %d on other orgs' records, not in the copy\n", v.Anchored, v.Unanchored)
	if c.BrokenAt == nil && c.LastSeq != nil {
		fmt.Printf("  the enterprise's whole chain, %d records, was sound when exported\n", c.Checked)
	}
	for _, p := range v.Problems {
		fmt.Println("PROBLEM:", p)
	}
	if len(v.Problems) > 0 {
		return export.ErrNotVerified
	}
	return nil
}

func auditShredCmd(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("hagane audit shred", flag.ContinueOnError)
	ent := fs.String("enterprise", "", "the enterprise's slug")
	subject := fs.String("subject", "", "the person's login, or principal id")
	reason := fs.String("reason", "", "why: the shred is audited")
	ref := fs.String("reference", "", "the erasure request's reference")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *ent == "" || *subject == "" || *reason == "" || fs.NArg() != 0 {
		return errors.New("usage: hagane audit shred --enterprise <slug> --subject <login or id> --reason <why> [--reference <ticket>]")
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
	var eid uuid.UUID
	if err := pool.QueryRow(ctx, `SELECT id FROM enterprises WHERE slug = $1`, *ent).Scan(&eid); err != nil {
		return fmt.Errorf("no enterprise %s: %w", *ent, err)
	}
	sid, err := uuid.Parse(*subject)
	if err != nil {
		if err := pool.QueryRow(ctx, `SELECT id FROM principals WHERE enterprise_id = $1 AND lower(login) = lower($2)
			ORDER BY deleted_at IS NULL DESC LIMIT 1`, eid, *subject).Scan(&sid); err != nil {
			return fmt.Errorf("no one called %s in %s: %w", *subject, *ent, err)
		}
	}
	operator := os.Getenv("USER")
	if u, err := user.Current(); err == nil {
		operator = u.Username
	}
	r, err := db.New(pool).ShredAuditSubject(ctx, db.ShredAuditSubjectParams{EnterpriseID: eid, Subject: sid, Reason: *reason,
		Reference: *ref, Operator: operator, At: time.Now()})
	if err != nil {
		return err
	}
	switch r.Status {
	case "shredded":
	case "held":
		return errors.New("a legal hold covers this person's records: release it first")
	default:
		return fmt.Errorf("not shredded: %s", r.Status)
	}
	slog.Info("audit trail shredded", "enterprise", *ent, "subject", sid, "shred", r.ShredID, "keys", r.Keys,
		"envelopes", r.Envelopes, "unsealed", r.Unsealed, "redacted", r.Redacted, "record", r.Seq)
	return nil
}
