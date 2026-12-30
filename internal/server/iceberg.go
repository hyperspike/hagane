package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// IcebergPrefix is where Hagane's read-only Iceberg REST catalog is
// (docs/design/audit-iceberg-and-shred.md, part 3): a client's uri is
// <Hagane>/iceberg, its warehouse the enterprise's slug, its token a
// Hagane token. It serves hosted tables only, and vends read-only
// credentials for them.
const IcebergPrefix = "/iceberg"

// icebergNamespace is the one namespace the catalog has.
const icebergNamespace = "hagane"

// icebergError is the REST catalog's error body.
type icebergError struct {
	status int
	typ    string
	msg    string
}

func (e *icebergError) Error() string { return e.msg }

func icebergErr(status int, typ, msg string) error {
	return &icebergError{status: status, typ: typ, msg: msg}
}

// Iceberg serves the catalog.
func (s *Server) Iceberg() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		err := s.iceberg(w, r)
		if err == nil {
			return
		}
		var e *icebergError
		if !errors.As(err, &e) {
			var p *Problem
			if errors.As(err, &p) && p.Status < 500 {
				e = &icebergError{status: p.Status, typ: "ForbiddenException", msg: p.Detail}
				if p.Status == http.StatusNotFound {
					e.typ = "NoSuchWarehouseException"
				}
			} else {
				if r.Context().Err() == nil {
					slog.ErrorContext(r.Context(), "iceberg catalog", "path", r.URL.Path, "err", err)
				}
				e = &icebergError{status: http.StatusInternalServerError, typ: "ServiceFailureException", msg: "Something went wrong."}
			}
		}
		if e.status == http.StatusUnauthorized {
			w.Header().Set("WWW-Authenticate", `Bearer realm="hagane"`)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(e.status)
		if r.Method != http.MethodHead {
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": e.msg, "type": e.typ, "code": e.status}})
		}
	})
}

func icebergJSON(w http.ResponseWriter, r *http.Request, v any) error {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	return json.NewEncoder(w).Encode(v)
}

func (s *Server) iceberg(w http.ResponseWriter, r *http.Request) error {
	rest, ok := strings.CutPrefix(r.URL.Path, IcebergPrefix+"/v1/")
	if !ok {
		return icebergErr(http.StatusNotFound, "NoSuchEndpointException", "There's nothing there.")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return icebergErr(http.StatusMethodNotAllowed, "BadRequestException", "Hagane's catalog is read-only.")
	}
	p, cred, err := s.icebergCaller(r)
	if err != nil {
		return err
	}
	segs := strings.Split(rest, "/")
	if segs[0] == "config" && len(segs) == 1 {
		slug := r.URL.Query().Get("warehouse")
		if slug == "" {
			return icebergErr(http.StatusBadRequest, "BadRequestException", "Set the catalog's warehouse to the enterprise's slug.")
		}
		var out map[string]any
		err := s.callerTx(r, p, cred, func(ctx context.Context, qs *db.Queries) error {
			if _, _, err := s.icebergLake(ctx, qs, slug); err != nil {
				return err
			}
			out = map[string]any{"defaults": map[string]string{}, "overrides": map[string]string{"prefix": slug},
				"endpoints": []string{"GET /v1/{prefix}/namespaces", "GET /v1/{prefix}/namespaces/{namespace}",
					"HEAD /v1/{prefix}/namespaces/{namespace}", "GET /v1/{prefix}/namespaces/{namespace}/tables",
					"GET /v1/{prefix}/namespaces/{namespace}/tables/{table}", "HEAD /v1/{prefix}/namespaces/{namespace}/tables/{table}",
					"GET /v1/{prefix}/namespaces/{namespace}/tables/{table}/credentials"}}
			return nil
		})
		if err != nil {
			return err
		}
		return icebergJSON(w, r, out)
	}
	if len(segs) < 2 || segs[1] != "namespaces" {
		return icebergErr(http.StatusNotFound, "NoSuchEndpointException", "There's nothing there.")
	}
	slug, path := segs[0], segs[2:]
	if len(path) >= 1 && path[0] != icebergNamespace {
		return icebergErr(http.StatusNotFound, "NoSuchNamespaceException", "The catalog has one namespace, hagane.")
	}
	var out any
	err = s.callerTx(r, p, cred, func(ctx context.Context, qs *db.Queries) error {
		eid, l, err := s.icebergLake(ctx, qs, slug)
		if err != nil {
			return err
		}
		switch {
		case len(path) == 0:
			out = map[string]any{"namespaces": [][]string{{icebergNamespace}}}
		case len(path) == 1:
			out = map[string]any{"namespace": []string{icebergNamespace}, "properties": map[string]string{}}
		case len(path) == 2 && path[1] == "tables":
			ids := []map[string]any{}
			for _, t := range l.tables() {
				ids = append(ids, map[string]any{"namespace": []string{icebergNamespace}, "name": t})
			}
			out = map[string]any{"identifiers": ids}
		case len(path) == 3 && path[1] == "tables":
			out, err = s.icebergLoad(ctx, r, eid, l, path[2])
		case len(path) == 4 && path[1] == "tables" && path[3] == "credentials":
			if _, ok := l.at[path[2]]; !ok {
				return icebergErr(http.StatusNotFound, "NoSuchTableException", "There's no such table.")
			}
			var creds []map[string]any
			creds, err = s.icebergVend(ctx, eid, l, path[2])
			out = map[string]any{"storage-credentials": creds}
		default:
			return icebergErr(http.StatusNotFound, "NoSuchEndpointException", "There's nothing there.")
		}
		return err
	})
	if err != nil {
		return err
	}
	return icebergJSON(w, r, out)
}

// icebergCaller is the request's principal: a bearer token's or a
// session's, never an agent's.
func (s *Server) icebergCaller(r *http.Request) (*Principal, *Credential, error) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || tok == "" {
		return nil, nil, icebergErr(http.StatusUnauthorized, "NotAuthorizedException", "Send a Hagane token: the catalog's token property.")
	}
	p, c, err := s.lookup(r.Context(), tok)
	if err != nil {
		return nil, nil, err
	}
	if p == nil || !bearerKind(c.Kind) {
		return nil, nil, icebergErr(http.StatusUnauthorized, "NotAuthorizedException", "Invalid token.")
	}
	if p.Kind == "agent" {
		return nil, nil, icebergErr(http.StatusForbidden, "ForbiddenException", "Agents don't read the audit log.")
	}
	s.sight(r, p, c)
	return p, c, nil
}

// icebergTables is a hosted export's tables, with their metadata files.
type icebergTables struct {
	l  db.GetAuditLakeRow
	at map[string]string // table: metadata file
}

func (t icebergTables) tables() []string {
	var out []string
	for _, name := range auditlake.Tables {
		if _, ok := t.at[name]; ok {
			out = append(out, name)
		}
	}
	return out
}

// icebergLake is enterprise slug's hosted export, if the caller may read
// it (enterprise.audit.read, through audit:read for a token).
func (s *Server) icebergLake(ctx context.Context, qs *db.Queries, slug string) (uuid.UUID, icebergTables, error) {
	a, err := qs.AuthorizeEnterprise(ctx, slug)
	if store.NotFound(err) {
		return uuid.Nil, icebergTables{}, icebergErr(http.StatusNotFound, "NoSuchWarehouseException", "There's no such enterprise.")
	}
	if err != nil {
		return uuid.Nil, icebergTables{}, err
	}
	if !slices.Contains(a.Effective, "enterprise.audit.read") {
		msg := "You need enterprise.audit.read."
		if slices.Contains(a.Held, "enterprise.audit.read") {
			msg = "Your token lacks enterprise.audit.read; the audit:read scope grants it."
		}
		return uuid.Nil, icebergTables{}, icebergErr(http.StatusForbidden, "ForbiddenException", msg)
	}
	rows, err := qs.GetAuditLake(ctx, a.EnterpriseID)
	if err != nil {
		return uuid.Nil, icebergTables{}, err
	}
	if len(rows) == 0 || rows[0].Mode != "hosted" || s.hosted == nil {
		return uuid.Nil, icebergTables{}, icebergErr(http.StatusNotFound, "NoSuchWarehouseException",
			"This enterprise's audit tables aren't hosted by Hagane: read them from its own bucket or catalog.")
	}
	t := icebergTables{l: rows[0], at: map[string]string{}}
	if m := rows[0].MetadataLocation; m != nil && *m != "" {
		t.at[auditlake.Table] = *m
	}
	others, err := qs.GetAuditLakeTables(ctx, a.EnterpriseID)
	if err != nil {
		return uuid.Nil, icebergTables{}, err
	}
	for _, o := range others {
		if slices.Contains(rows[0].Tables, o.Name) {
			t.at[o.Name] = o.MetadataLocation
		}
	}
	return a.EnterpriseID, t, nil
}

// icebergLoad is loadTable's result: the table's metadata and, when the
// client asks for them, credentials to read it with.
func (s *Server) icebergLoad(ctx context.Context, r *http.Request, eid uuid.UUID, l icebergTables, name string) (any, error) {
	loc, ok := l.at[name]
	if !ok {
		return nil, icebergErr(http.StatusNotFound, "NoSuchTableException", "There's no such table.")
	}
	meta, err := s.hosted.Metadata(ctx, eid, loc)
	if err != nil {
		return nil, err
	}
	out := map[string]any{"metadata-location": loc, "metadata": meta, "config": map[string]string{}}
	if r.Method == http.MethodHead {
		return out, nil
	}
	if strings.Contains(r.Header.Get("X-Iceberg-Access-Delegation"), "vended-credentials") && s.hosted.Options().ReaderRole != "" {
		creds, err := s.icebergVend(ctx, eid, l, name)
		if err != nil {
			return nil, err
		}
		out["storage-credentials"] = creds
		out["config"] = creds[0]["config"]
	}
	return out, nil
}

// icebergVend is read-only credentials for the enterprise's tables, as
// storage-credentials, and the audit record that says who took them.
func (s *Server) icebergVend(ctx context.Context, eid uuid.UUID, l icebergTables, name string) ([]map[string]any, error) {
	conf, exp, err := s.hosted.Vend(ctx, eid)
	if err != nil {
		return nil, err
	}
	stateFrom(ctx).resource = "audit_lake:" + eid.String()
	if err := s.record(ctx, AuditRecord{Event: "audit.lake.credentials_vended", Operation: "icebergCredentials",
		Resource: "audit_lake:" + eid.String(), Detail: map[string]any{"table": name, "expires_at": exp.UTC().Format(time.RFC3339)}}, ""); err != nil {
		return nil, err
	}
	return []map[string]any{{"prefix": l.l.Warehouse + "/", "config": conf}}, nil
}
