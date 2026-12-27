package main

import (
	"context"
	"errors"
	"fmt"

	"github.com/hyperspike/hagane/internal/export"
)

// auditCmd is hagane audit verify <dir>: an org export's audit log,
// checked without Hagane (docs/reference/export-format.md).
func auditCmd(_ context.Context, args []string) error {
	if len(args) != 2 || args[0] != "verify" {
		return errors.New("usage: hagane audit verify <unpacked export>")
	}
	v, err := export.Verify(args[1])
	if err != nil {
		return err
	}
	c := v.Chain
	fmt.Printf("%d records of %s's audit log, through seq %d\n", v.Records, c.Enterprise, c.ThroughSeq)
	fmt.Printf("  each record's hash is of its text and its predecessor's: checked\n")
	fmt.Printf("  %d linked to the record before them in the copy; the rest follow other orgs' records\n", v.Linked)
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
