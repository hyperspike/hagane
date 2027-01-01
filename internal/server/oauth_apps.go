package server

import (
	"context"
	"net/http"

	"github.com/hyperspike/hagane/internal/api"
)

// OAuth apps (docs/design/tool-compat.md §5). The spec lands first; until
// the handlers do, each operation answers 501.

func oauthAppsNotYet() error {
	return problem(http.StatusNotImplemented, "not_implemented", "OAuth apps aren't served yet.")
}

func (s *Server) ListEnterpriseOAuthApps(context.Context, api.ListEnterpriseOAuthAppsRequestObject) (api.ListEnterpriseOAuthAppsResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) CreateEnterpriseOAuthApp(context.Context, api.CreateEnterpriseOAuthAppRequestObject) (api.CreateEnterpriseOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) DeleteEnterpriseOAuthApp(context.Context, api.DeleteEnterpriseOAuthAppRequestObject) (api.DeleteEnterpriseOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) GetEnterpriseOAuthApp(context.Context, api.GetEnterpriseOAuthAppRequestObject) (api.GetEnterpriseOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) UpdateEnterpriseOAuthApp(context.Context, api.UpdateEnterpriseOAuthAppRequestObject) (api.UpdateEnterpriseOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) RegenerateEnterpriseOAuthAppSecret(context.Context, api.RegenerateEnterpriseOAuthAppSecretRequestObject) (api.RegenerateEnterpriseOAuthAppSecretResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) ListOrgOAuthApps(context.Context, api.ListOrgOAuthAppsRequestObject) (api.ListOrgOAuthAppsResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) CreateOrgOAuthApp(context.Context, api.CreateOrgOAuthAppRequestObject) (api.CreateOrgOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) DeleteOrgOAuthApp(context.Context, api.DeleteOrgOAuthAppRequestObject) (api.DeleteOrgOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) GetOrgOAuthApp(context.Context, api.GetOrgOAuthAppRequestObject) (api.GetOrgOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) UpdateOrgOAuthApp(context.Context, api.UpdateOrgOAuthAppRequestObject) (api.UpdateOrgOAuthAppResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) RegenerateOrgOAuthAppSecret(context.Context, api.RegenerateOrgOAuthAppSecretRequestObject) (api.RegenerateOrgOAuthAppSecretResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) GetOAuthAuthorization(context.Context, api.GetOAuthAuthorizationRequestObject) (api.GetOAuthAuthorizationResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) ApproveOAuthAuthorization(context.Context, api.ApproveOAuthAuthorizationRequestObject) (api.ApproveOAuthAuthorizationResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) DenyOAuthAuthorization(context.Context, api.DenyOAuthAuthorizationRequestObject) (api.DenyOAuthAuthorizationResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) ListUserOAuthGrants(context.Context, api.ListUserOAuthGrantsRequestObject) (api.ListUserOAuthGrantsResponseObject, error) {
	return nil, oauthAppsNotYet()
}

func (s *Server) RevokeUserOAuthGrant(context.Context, api.RevokeUserOAuthGrantRequestObject) (api.RevokeUserOAuthGrantResponseObject, error) {
	return nil, oauthAppsNotYet()
}
