package server_test

import (
	"testing"

	"github.com/hyperspike/hagane/internal/fixture"
)

// An enterprise's owners see the cell's licence: a new cell is in its
// trial, with no seat limit. A member doesn't.
func TestGetLicence(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	g, err := h.as(fixture.TokenAlice).GetLicenceWithResponse(ctx, "acme")
	want(t, "an owner", g, err, 200)
	if l := g.JSON200; l.State != "trial" || l.ReadOnly || l.Seats != 0 || l.SeatsUsed == 0 || l.Reason == "" || l.Ends == nil || l.Customer != nil {
		t.Fatalf("%+v", l)
	}
	g, err = h.as(fixture.TokenDave).GetLicenceWithResponse(ctx, "acme")
	want(t, "a member", g, err, 403)
}
