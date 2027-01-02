package server

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Crypto-shredding a person's audit trail, and the Iceberg export (00520,
// 00521; docs/design/audit-iceberg-and-shred.md).

// reveal is rows with their people opened, where they were sealed.
func (s *Server) reveal(ctx context.Context, eid uuid.UUID, rows []auditlog.Row) ([]auditlog.Revealed, error) {
	rv, err := auditlog.RevealOr(ctx, s.auditKeys, q(ctx), eid, rows)
	if err != nil {
		return nil, internalError(err)
	}
	return rv, nil
}

func (s *Server) ShredAuditSubject(ctx context.Context, req api.ShredAuditSubjectRequestObject) (api.ShredAuditSubjectResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	if strings.TrimSpace(b.Reason) == "" {
		return nil, invalid("reason", "say why: a shred is audited, and can't be undone")
	}
	subject, err := uuid.Parse(b.Subject)
	if err != nil {
		if subject, err = q(ctx).PrincipalByLogin(ctx, b.Subject); errors.Is(err, pgx.ErrNoRows) {
			return nil, problem(http.StatusNotFound, "not_found", "No one with that login.")
		} else if err != nil {
			return nil, internalError(err)
		}
	}
	st := stateFrom(ctx)
	r, err := q(ctx).ShredAuditSubject(ctx, db.ShredAuditSubjectParams{EnterpriseID: eid, Subject: subject, Reason: b.Reason,
		Reference: b.Reference, SourceIp: st.sourceIP, UserAgent: st.userAgent, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	switch r.Status {
	case "shredded":
	case "held":
		return nil, problem(http.StatusConflict, "legal_hold",
			"A legal hold covers this person's records; release it before shredding them.")
	case "forbidden":
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners shred an audit trail.")
	case "not_found":
		return nil, problem(http.StatusNotFound, "not_found", "That person has no audit trail in this enterprise.")
	default:
		return nil, invalid("subject", "not a person whose audit trail can be shredded")
	}
	// The database wrote the shred's own record, in the chain, with the
	// redactions' root: the middleware's would be a second.
	st.replayed = true
	rows, err := q(ctx).ListAuditShreds(ctx, db.ListAuditShredsParams{EnterpriseID: eid, Lim: 100})
	if err != nil {
		return nil, internalError(err)
	}
	for _, x := range rows {
		if x.ID == r.ShredID {
			return api.ShredAuditSubject201JSONResponse(auditShred(x)), nil
		}
	}
	return nil, internalError(errors.New("a shred that isn't listed"))
}

func auditShred(x db.ListAuditShredsRow) api.AuditShred {
	return api.AuditShred{Id: x.ID, SubjectId: x.SubjectID, Reason: x.Reason, Reference: x.Reference, RequestedBy: x.RequestedBy,
		Operator: x.Operator, At: x.At, Keys: x.Keys, Envelopes: x.Envelopes, Records: x.Unsealed, Redacted: x.Redacted, Seq: x.Seq}
}

func (s *Server) ListAuditShreds(ctx context.Context, req api.ListAuditShredsRequestObject) (api.ListAuditShredsResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	rows, err := q(ctx).ListAuditShreds(ctx, db.ListAuditShredsParams{EnterpriseID: eid, Lim: 1000})
	if err != nil {
		return nil, internalError(err)
	}
	page := api.AuditShredPage{Items: []api.AuditShred{}}
	for _, x := range rows {
		page.Items = append(page.Items, auditShred(x))
	}
	return api.ListAuditShreds200JSONResponse(page), nil
}

// --- the Iceberg export ---

func noLake() error {
	return problem(http.StatusNotFound, "not_found", "This enterprise doesn't export its audit log to a table.")
}

func (s *Server) auditLake(ctx context.Context, eid uuid.UUID) (api.AuditLake, error) {
	rows, err := q(ctx).GetAuditLake(ctx, eid)
	if err != nil {
		return api.AuditLake{}, internalError(err)
	}
	if len(rows) == 0 {
		return api.AuditLake{}, noLake()
	}
	l := rows[0]
	out := api.AuditLake{Enabled: l.Enabled, Mode: api.AuditLakeMode(l.Mode), Warehouse: l.Warehouse, Region: l.Region,
		Endpoint: l.Endpoint, PathStyle: l.PathStyle, Auth: api.AuditLakeAuth(l.Auth), AccessKeyId: l.AccessKeyID,
		RoleArn: l.RoleArn, Audience: l.Audience, StsEndpoint: l.StsEndpoint, Subject: auditlake.Subject(l.Slug),
		TenantId: l.TenantID, ClientId: l.ClientID, ServiceAccount: l.ServiceAccount, KmsKey: l.KmsKey,
		Tables: []api.AuditLakeTableName{}, IntervalMinutes: int(l.IntervalMinutes),
		TableLocation: auditlake.Location(l.Warehouse), ThroughSeq: l.ThroughSeq, LastError: l.LastError,
		RestCatalog: s.baseURL + IcebergPrefix}
	for _, t := range l.Tables {
		out.Tables = append(out.Tables, api.AuditLakeTableName(t))
	}
	if l.Catalog != "" {
		auth := api.AuditLakeCatalogAuth(l.CatalogAuth)
		if auth == "" {
			auth = api.AuditLakeCatalogAuthNone
		}
		out.Catalog = api.AuditLakeCatalog{Kind: api.AuditLakeCatalogKind(l.Catalog), Uri: l.CatalogUri,
			Warehouse: l.CatalogWarehouse, Namespace: l.CatalogNamespace, CatalogId: l.CatalogID, Auth: auth,
			Scope: l.CatalogScope, SyncedLocation: l.CatalogSynced, LastError: l.CatalogError}
	}
	audit := api.AuditLakeTable{Name: auditlake.Table, Location: auditlake.Location(l.Warehouse), LastError: l.LastError}
	if l.MetadataLocation != nil {
		out.MetadataLocation, audit.MetadataLocation = *l.MetadataLocation, *l.MetadataLocation
	}
	if l.LastAttemptAt != nil {
		out.LastAttemptAt = *l.LastAttemptAt
	}
	if l.LastSuccessAt != nil {
		out.LastSuccessAt, audit.LastSuccessAt = *l.LastSuccessAt, *l.LastSuccessAt
	}
	out.TableStatus = []api.AuditLakeTable{audit}
	ts, err := q(ctx).GetAuditLakeTables(ctx, eid)
	if err != nil {
		return api.AuditLake{}, internalError(err)
	}
	have := map[string]db.GetAuditLakeTablesRow{}
	for _, t := range ts {
		have[t.Name] = t
	}
	for _, name := range l.Tables {
		st := api.AuditLakeTable{Name: name, Location: auditlake.TableLocation(l.Warehouse, name)}
		if t, ok := have[name]; ok {
			st.MetadataLocation, st.ThroughAt, st.LastError = t.MetadataLocation, t.ThroughAt, t.LastError
			if t.LastSuccessAt != nil {
				st.LastSuccessAt = *t.LastSuccessAt
			}
		}
		out.TableStatus = append(out.TableStatus, st)
	}
	return out, nil
}

func (s *Server) GetAuditLake(ctx context.Context, req api.GetAuditLakeRequestObject) (api.GetAuditLakeResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	out, err := s.auditLake(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.GetAuditLake200JSONResponse(out), nil
}

// lakeEndpoint checks an S3 or STS endpoint: https to a public address,
// unless the operator lets Hagane reach private ones.
func (s *Server) lakeEndpoint(ctx context.Context, field, v string) error {
	if v == "" {
		return nil
	}
	u, err := url.Parse(v)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return invalid(field, "an https:// URL")
	}
	if s.imports.Insecure {
		return nil
	}
	if u.Scheme != "https" {
		return invalid(field, "https: this server reaches http endpoints only when it may reach private addresses")
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
	if err != nil || len(ips) == 0 {
		return invalid(field, "its host doesn't resolve from here")
	}
	for _, ip := range ips {
		if !egress.Public(ip.IP) {
			return invalid(field, "its host is a private address, which this server doesn't reach")
		}
	}
	return nil
}

func (s *Server) UpdateAuditLake(ctx context.Context, req api.UpdateAuditLakeRequestObject) (api.UpdateAuditLakeResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	b := req.Body
	p := db.SetAuditLakeParams{EnterpriseID: eid, Enabled: b.Enabled == nil || *b.Enabled, Mode: string(b.Mode),
		Warehouse: strings.TrimSuffix(b.Warehouse, "/"), Region: b.Region, Endpoint: b.Endpoint, PathStyle: b.PathStyle,
		Auth: string(b.Auth), Audience: b.Audience, IntervalMinutes: int32(b.IntervalMinutes), KmsKey: b.KmsKey, // #nosec G115 -- interval_minutes is 1 to 1440, the spec's bounds
		Tables: []string{}, CatalogNamespace: "hagane", At: s.now()}
	if p.Mode == "" {
		p.Mode = string(api.AuditLakeModeCustomer)
	}
	if p.Region == "" {
		p.Region = "us-east-1"
	}
	if p.IntervalMinutes == 0 {
		p.IntervalMinutes = 5
	}
	for _, t := range b.Tables {
		if !slices.Contains(p.Tables, string(t)) {
			p.Tables = append(p.Tables, string(t))
		}
	}
	slices.Sort(p.Tables)
	if p.Mode == string(api.AuditLakeModeHosted) {
		if err := s.hostedLake(ctx, &p, b); err != nil {
			return nil, err
		}
	} else if err := s.customerLake(ctx, eid, &p, b); err != nil {
		return nil, err
	}
	if err := s.lakeCatalog(ctx, eid, &p, b.Catalog); err != nil {
		return nil, err
	}
	err = q(ctx).SetAuditLake(ctx, p)
	switch {
	case store.IsCode(err, "42501"):
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners export its audit log.")
	case store.IsCode(err, "23514"):
		return nil, invalid("secret_access_key", "static credentials need their secret, and a catalog's auth its secret")
	case err != nil:
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "audit_lake:" + eid.String()
	st.detail = map[string]any{"mode": p.Mode, "warehouse": p.Warehouse, "endpoint": p.Endpoint, "auth": p.Auth,
		"role_arn": p.RoleArn, "tenant_id": p.TenantID, "client_id": p.ClientID, "service_account": p.ServiceAccount,
		"kms_key": p.KmsKey, "tables": p.Tables, "catalog": p.Catalog, "catalog_uri": p.CatalogUri,
		"enabled": p.Enabled, "interval_minutes": p.IntervalMinutes, "secret_changed": p.Secret != "",
		"catalog_secret_changed": p.CatalogSecret != ""}
	out, err := s.auditLake(ctx, eid)
	if err != nil {
		return nil, err
	}
	return api.UpdateAuditLake200JSONResponse(out), nil
}

// hostedLake fills p for hosted tables: Hagane's own bucket, under the
// enterprise's id, with Hagane's own credentials.
func (s *Server) hostedLake(ctx context.Context, p *db.SetAuditLakeParams, b *api.SetAuditLake) error {
	h := s.lakeHosted
	if h.Warehouse == "" {
		return problem(http.StatusServiceUnavailable, "not_configured",
			"This server has no bucket for hosted tables (HAGANE_AUDIT_LAKE_HOSTED).")
	}
	if b.Warehouse != "" || b.Auth != "" && b.Auth != api.AuditLakeAuthHosted || b.AccessKeyId != "" || b.SecretAccessKey != "" ||
		b.RoleArn != "" || b.Endpoint != "" || b.KmsKey != "" {
		return invalid("mode", "hosted tables are in Hagane's own bucket, with its own credentials and key: leave warehouse, credentials, endpoint and kms_key out")
	}
	p.Warehouse, p.Auth, p.Region = h.HostedWarehouse(p.EnterpriseID.String()), string(api.AuditLakeAuthHosted), h.Region
	if p.Region == "" {
		p.Region = "us-east-1"
	}
	p.Endpoint, p.PathStyle, p.Audience = "", false, ""
	return nil
}

// customerLake checks and fills p for the enterprise's own bucket.
func (s *Server) customerLake(ctx context.Context, eid uuid.UUID, p *db.SetAuditLakeParams, b *api.SetAuditLake) error {
	w, err := auditlake.ParseWarehouse(p.Warehouse)
	if err != nil {
		return invalid("warehouse", "s3://bucket/prefix, gs://bucket/prefix or abfss://container@account.dfs.core.windows.net/prefix")
	}
	if err := s.lakeEndpoint(ctx, "endpoint", b.Endpoint); err != nil {
		return err
	}
	switch b.Auth {
	case api.AuditLakeAuthStatic:
		if w.Scheme == "s3" && b.AccessKeyId == "" {
			return invalid("access_key_id", "static credentials need an access key")
		}
		p.AccessKeyID = b.AccessKeyId
		if b.SecretAccessKey != "" {
			if p.Secret, err = s.sealSecret(ctx, "audit_lakes", "secret", eid, b.SecretAccessKey); err != nil {
				return err
			}
		}
	case api.AuditLakeAuthWebIdentity:
		if err := s.lakeEndpoint(ctx, "sts_endpoint", b.StsEndpoint); err != nil {
			return err
		}
		p.StsEndpoint = b.StsEndpoint
		switch w.Scheme {
		case "s3":
			if !strings.HasPrefix(b.RoleArn, "arn:") {
				return invalid("role_arn", "web identity needs the role to assume, arn:aws:iam::<account>:role/<name>")
			}
			p.RoleArn = b.RoleArn
			if p.Audience == "" {
				p.Audience = "sts.amazonaws.com"
			}
		case "gs":
			if !strings.HasPrefix(b.Audience, "//iam.googleapis.com/") {
				return invalid("audience", "GCS web identity needs the workload identity provider, //iam.googleapis.com/projects/<n>/locations/global/workloadIdentityPools/<pool>/providers/<provider>")
			}
			p.ServiceAccount = b.ServiceAccount
		default:
			if b.TenantId == "" || b.ClientId == "" {
				return invalid("client_id", "Azure web identity needs the tenant and the client id of the app registration with the federated credential")
			}
			p.TenantID, p.ClientID = b.TenantId, b.ClientId
			if p.Audience == "" {
				p.Audience = auditlake.AzureAudience
			}
		}
	default:
		return invalid("auth", "static or web_identity")
	}
	return nil
}

// lakeCatalog fills p's catalog from c: none when it's absent.
func (s *Server) lakeCatalog(ctx context.Context, eid uuid.UUID, p *db.SetAuditLakeParams, c api.SetAuditLakeCatalog) error {
	if c.Kind == "" {
		return nil
	}
	p.Catalog, p.CatalogUri, p.CatalogWarehouse, p.CatalogID, p.CatalogScope = string(c.Kind), c.Uri, c.Warehouse, c.CatalogId, c.Scope
	if c.Namespace != "" {
		p.CatalogNamespace = c.Namespace
	}
	if c.Auth != api.AuditLakeCatalogAuthNone {
		p.CatalogAuth = string(c.Auth)
	}
	switch c.Kind {
	case api.Glue:
		if !strings.HasPrefix(p.Warehouse, "s3://") {
			return invalid("catalog", "glue needs an s3 warehouse: it uses the export's AWS credentials")
		}
		if p.CatalogAuth != "" {
			return invalid("catalog.auth", "glue uses the export's AWS credentials")
		}
		if err := s.lakeEndpoint(ctx, "catalog.uri", c.Uri); err != nil {
			return err
		}
	case api.Rest:
		if c.Uri == "" {
			return invalid("catalog.uri", "a REST catalog needs its URL")
		}
		if err := s.lakeEndpoint(ctx, "catalog.uri", c.Uri); err != nil {
			return err
		}
	default:
		return invalid("catalog.kind", "glue or rest")
	}
	if c.Secret != "" {
		if p.CatalogAuth == "" {
			return invalid("catalog.secret", "a secret is for auth token or oauth2")
		}
		var err error
		if p.CatalogSecret, err = s.sealSecret(ctx, "audit_lakes", "catalog_secret", eid, c.Secret); err != nil {
			return err
		}
	}
	return nil
}

// DeleteAuditLake stops the export. The table stays where it is, the
// customer's; setting it again carries on from where it got.
func (s *Server) DeleteAuditLake(ctx context.Context, req api.DeleteAuditLakeRequestObject) (api.DeleteAuditLakeResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	n, err := q(ctx).DisableAuditLake(ctx, db.DisableAuditLakeParams{EnterpriseID: eid, At: s.now()})
	if err != nil {
		return nil, internalError(err)
	}
	if n == 0 {
		return nil, noLake()
	}
	stateFrom(ctx).resource = "audit_lake:" + eid.String()
	return api.DeleteAuditLake204Response{}, nil
}
