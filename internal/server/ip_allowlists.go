package server

import (
	"context"
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// IP allowlists (00117) are enforced in Postgres, where SSO is, from the
// address each request transaction carries. These show and replace an
// org's list, or its enterprise's (org ""), whole.

func (s *Server) ipAllowlist(ctx context.Context, org string) (api.IPAllowlist, error) {
	row, err := q(ctx).IPAllowlist(ctx, org)
	if err != nil {
		return api.IPAllowlist{}, internalError(err)
	}
	if !row.Found {
		return api.IPAllowlist{}, notFound()
	}
	out := api.IPAllowlist{Enabled: row.Enabled, Entries: make([]api.IPAllowlistEntry, len(row.Cidrs)), YourIp: requestIP(ctx)}
	for i, c := range row.Cidrs {
		out.Entries[i] = api.IPAllowlistEntry{Cidr: c, Description: row.Descriptions[i], CreatedAt: row.Created[i]}
	}
	return out, nil
}

func (s *Server) setIPAllowlist(ctx context.Context, org string, body *api.IPAllowlist) (api.IPAllowlist, error) {
	arg := db.SetIPAllowlistParams{OrgLogin: org, Enabled: body.Enabled, Cidrs: []netip.Prefix{}, Descriptions: []string{}}
	for i, e := range body.Entries {
		p, err := parseCIDR(e.Cidr)
		if err != nil {
			return api.IPAllowlist{}, invalid("entries", "entry "+strconv.Itoa(i+1)+": "+err.Error())
		}
		arg.Cidrs = append(arg.Cidrs, p)
		arg.Descriptions = append(arg.Descriptions, strings.TrimSpace(e.Description))
	}
	was, err := s.ipAllowlist(ctx, org)
	if err != nil {
		return api.IPAllowlist{}, err
	}
	switch res, err := q(ctx).SetIPAllowlist(ctx, arg); {
	case err != nil:
		return api.IPAllowlist{}, internalError(err)
	case res == "lockout":
		return api.IPAllowlist{}, problem(http.StatusConflict, "lockout",
			"The list doesn't hold your own address ("+requestIP(ctx)+"): turned on, it would shut you out. Add it first.")
	case res == "forbidden":
		return api.IPAllowlist{}, notFound()
	case res != "":
		return api.IPAllowlist{}, invalid("entries", res)
	}
	out, err := s.ipAllowlist(ctx, org)
	if err != nil {
		return api.IPAllowlist{}, err
	}
	cidrs := func(l api.IPAllowlist) []string {
		c := make([]string, len(l.Entries))
		for i, e := range l.Entries {
			c[i] = e.Cidr
		}
		return c
	}
	st := stateFrom(ctx)
	st.detail = map[string]any{"enabled": out.Enabled, "was_enabled": was.Enabled, "cidrs": cidrs(out), "was_cidrs": cidrs(was)}
	return out, nil
}

// parseCIDR takes a network or one address, IPv4 or IPv6, as Postgres
// stores it: masked to its network.
func parseCIDR(s string) (netip.Prefix, error) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "/") {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return netip.Prefix{}, errNotCIDR
		}
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, errNotCIDR
	}
	return p.Masked(), nil
}

var errNotCIDR = errors.New("not a network (such as 203.0.113.0/24) or an address")

// requestIP is the address the request transaction carries.
func requestIP(ctx context.Context) string {
	ip, err := q(ctx).RequestIP(ctx)
	if err != nil {
		return ""
	}
	return ip
}

func (s *Server) GetOrgIPAllowlist(ctx context.Context, req api.GetOrgIPAllowlistRequestObject) (api.GetOrgIPAllowlistResponseObject, error) {
	l, err := s.ipAllowlist(ctx, req.Org)
	if err != nil {
		return nil, err
	}
	return api.GetOrgIPAllowlist200JSONResponse(l), nil
}

func (s *Server) SetOrgIPAllowlist(ctx context.Context, req api.SetOrgIPAllowlistRequestObject) (api.SetOrgIPAllowlistResponseObject, error) {
	l, err := s.setIPAllowlist(ctx, req.Org, req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetOrgIPAllowlist200JSONResponse(l), nil
}

func (s *Server) GetEnterpriseIPAllowlist(ctx context.Context, _ api.GetEnterpriseIPAllowlistRequestObject) (api.GetEnterpriseIPAllowlistResponseObject, error) {
	l, err := s.ipAllowlist(ctx, "")
	if err != nil {
		return nil, err
	}
	return api.GetEnterpriseIPAllowlist200JSONResponse(l), nil
}

func (s *Server) SetEnterpriseIPAllowlist(ctx context.Context, req api.SetEnterpriseIPAllowlistRequestObject) (api.SetEnterpriseIPAllowlistResponseObject, error) {
	l, err := s.setIPAllowlist(ctx, "", req.Body)
	if err != nil {
		return nil, err
	}
	return api.SetEnterpriseIPAllowlist200JSONResponse(l), nil
}
