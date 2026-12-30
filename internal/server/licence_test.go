package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
)

// An enterprise's owners see the cell's licence: a new cell doesn't
// enforce one (off), so it has no trial and no seat limit. A member
// doesn't see it.
func TestGetLicence(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	g, err := h.as(fixture.TokenAlice).GetLicenceWithResponse(ctx, "acme")
	want(t, "an owner", g, err, 200)
	if l := g.JSON200; l.State != "off" || l.ReadOnly || l.Seats != 0 || l.SeatsUsed == 0 || l.Reason != "" || l.Ends != nil || l.Customer != nil {
		t.Fatalf("%+v", l)
	}
	g, err = h.as(fixture.TokenDave).GetLicenceWithResponse(ctx, "acme")
	want(t, "a member", g, err, 403)
}
