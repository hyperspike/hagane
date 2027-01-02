package auditlake

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/iceberg-go"
	"github.com/apache/iceberg-go/table"
	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/store/db"
)

// signalLag is how far behind now the export reads signals and findings:
// a batch is written in one short transaction, its rows stamped with its
// start, so a later one may still be committing.
const signalLag = time.Minute

// other is a table beside audit_events in a run: signals or findings,
// with its cursor.
type other struct {
	name string
	cat  *catalog
	tbl  *table.Table
	// The cursor: rows after (at, id) are still to go. pending is the one
	// the next commit moves it to.
	at, pendingAt time.Time
	id, pendingID string
	// gap says rows went before they could be exported.
	gap     string
	append  func(ctx context.Context, r *run, o *other) (int, error)
	rewrite func(ctx context.Context, tbl *table.Table, subject, shred uuid.UUID) (*table.Table, error)
}

func (r *run) openOther(ctx context.Context, name string) (*other, error) {
	o := &other{name: name, cat: r.catalog(name)}
	var sc *iceberg.Schema
	var spec iceberg.PartitionSpec
	var err error
	switch name {
	case SignalsTable:
		sc = SignalsSchema()
		spec, err = iceberg.NewPartitionSpecOpts(
			iceberg.AddPartitionFieldByName("at", "at_day", iceberg.DayTransform{}, sc, nil),
			iceberg.AddPartitionFieldByName("class", "class", iceberg.IdentityTransform{}, sc, nil))
		o.append, o.rewrite, o.id = appendSignals, rewriteSignals, "0"
	case FindingsTable:
		sc = FindingsSchema()
		spec, err = iceberg.NewPartitionSpecOpts(
			iceberg.AddPartitionFieldByName("raised_at", "raised_day", iceberg.DayTransform{}, sc, nil))
		o.append, o.rewrite, o.id = appendFindings, rewriteFindings, uuid.Nil.String()
	default:
		return nil, fmt.Errorf("no table %q", name)
	}
	if err != nil {
		return nil, err
	}
	ts, err := r.q.AuditLakeTables(ctx, db.AuditLakeTablesParams{EnterpriseID: r.d.EnterpriseID, Generation: r.d.Generation})
	if err != nil {
		return nil, err
	}
	current := ""
	for _, t := range ts {
		if t.Name == name {
			current, o.at, o.id = t.MetadataLocation, t.ThroughAt, t.ThroughID
		}
	}
	o.cat.commit = func(ctx context.Context, old, new string) (bool, error) {
		at, id := o.at, o.id
		if o.pendingID != "" {
			at, id = o.pendingAt, o.pendingID
		}
		ok, err := r.q.AuditLakeTableCommit(ctx, db.AuditLakeTableCommitParams{EnterpriseID: r.d.EnterpriseID,
			Generation: r.d.Generation, Name: name, Old: old, New: new, ThroughAt: at, ThroughID: id, At: r.x.opt.Now().UTC()})
		if ok {
			o.at, o.id, o.pendingID = at, id, ""
		}
		return ok, err
	}
	if o.tbl, err = o.cat.open(ctx, current, sc, spec); err != nil {
		return nil, err
	}
	return o, nil
}

// summary is a snapshot's summary for a batch through (at, id).
func summary(at time.Time, id string) iceberg.Properties {
	return iceberg.Properties{"hagane.through-at": at.UTC().Format(time.RFC3339Nano), "hagane.through-id": id}
}

func strp(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func idp(id *uuid.UUID) string {
	if id == nil || *id == uuid.Nil {
		return ""
	}
	return id.String()
}

// appendSignals appends the signals recorded since the cursor.
func appendSignals(ctx context.Context, r *run, o *other) (int, error) {
	st := r.x.opt.Signals
	if st == nil {
		return 0, nil
	}
	id, _ := strconv.ParseInt(o.id, 10, 64)
	if id != 0 {
		kept, err := st.Kept(ctx, r.d.EnterpriseID, o.at, id)
		if err != nil {
			return 0, err
		}
		if !kept {
			o.gap = fmt.Sprintf("signals recorded after %s may have aged out of the signals database before they were exported",
				o.at.UTC().Format(time.RFC3339))
		}
	}
	n := 0
	for range 10 {
		id, _ := strconv.ParseInt(o.id, 10, 64)
		rows, err := st.Recorded(ctx, r.d.EnterpriseID, nil, o.at, id, r.x.opt.Now().Add(-signalLag), r.x.opt.Batch)
		if err != nil || len(rows) == 0 {
			return n, err
		}
		names, err := r.names(ctx, rows)
		if err != nil {
			return n, err
		}
		rs := make([]signalRow, len(rows))
		for i, g := range rows {
			s := signalRow{ID: g.ID, At: g.At, RecordedAt: g.RecordedAt, EnterpriseID: r.d.EnterpriseID.String(),
				Enterprise: r.d.Slug, Class: g.Class, Outcome: g.Outcome, OrgID: idp(g.OrgID), RepoID: idp(g.RepoID),
				PrincipalID: idp(g.PrincipalID), PrincipalKind: g.PrincipalKind, OnBehalfOf: idp(g.OnBehalfOf),
				CredentialID: idp(g.CredentialID), Run: g.Run, RequestID: g.RequestID, SourceIP: strp(g.SourceIP),
				Country: strp(g.Country), City: strp(g.City), UserAgent: strp(g.UserAgent)}
			s.Org, s.Repo = names[idp(g.OrgID)], names[idp(g.RepoID)]
			s.Principal, s.OnBehalf = strp(names[s.PrincipalID]), strp(names[s.OnBehalfOf])
			if g.ASN != 0 {
				asn := g.ASN
				s.ASN = &asn
			}
			if len(g.Detail) > 0 {
				b, err := json.Marshal(g.Detail)
				if err != nil {
					return n, err
				}
				s.Detail = strp(string(b))
			}
			for _, p := range []string{s.PrincipalID, s.OnBehalfOf} {
				if p != "" && r.shredded[p] {
					s.forget(p)
				}
			}
			rs[i] = s
		}
		sc, err := arrowSchema(o.tbl)
		if err != nil {
			return n, err
		}
		rec, err := grecord(sc, signalCols, rs)
		if err != nil {
			return n, err
		}
		last := rows[len(rows)-1]
		lastID := strconv.FormatInt(last.ID, 10)
		if o.tbl, err = appendRecord(ctx, o.tbl, rec, summary(last.RecordedAt, lastID), func() {
			o.pendingAt, o.pendingID = last.RecordedAt, lastID
		}); err != nil {
			return n, err
		}
		n += len(rows)
		if len(rows) < r.x.opt.Batch {
			break
		}
	}
	return n, nil
}

// names are the logins, org logins and repo names a batch of signals
// names, by id.
func (r *run) names(ctx context.Context, rows []signals.Signal) (map[string]string, error) {
	var ps, os, rs []uuid.UUID
	for _, g := range rows {
		for _, p := range []*uuid.UUID{g.PrincipalID, g.OnBehalfOf} {
			if p != nil {
				ps = append(ps, *p)
			}
		}
		if g.OrgID != nil {
			os = append(os, *g.OrgID)
		}
		if g.RepoID != nil {
			rs = append(rs, *g.RepoID)
		}
	}
	got, err := r.q.StreamSignalNames(ctx, db.StreamSignalNamesParams{Principals: ps, Orgs: os, Repos: rs})
	if err != nil {
		return nil, err
	}
	out := map[string]string{"": ""}
	for _, g := range got {
		out[g.ID.String()] = g.Name
	}
	return out, nil
}

func rewriteSignals(ctx context.Context, tbl *table.Table, subject, shred uuid.UUID) (*table.Table, error) {
	s := subject.String()
	filter := iceberg.NewOr(iceberg.EqualTo(iceberg.Reference("principal_id"), s), iceberg.EqualTo(iceberg.Reference("on_behalf_of"), s))
	return rewriteWith(ctx, tbl, filter, shred, func(at arrow.Table, sc *arrow.Schema) (arrow.RecordBatch, int, error) {
		rs, err := gread(at, signalCols)
		if err != nil || len(rs) == 0 {
			return nil, 0, err
		}
		for i := range rs {
			rs[i].forget(s)
		}
		rec, err := grecord(sc, signalCols, rs)
		return rec, len(rs), err
	})
}

// appendFindings appends the findings raised since the cursor.
func appendFindings(ctx context.Context, r *run, o *other) (int, error) {
	n := 0
	for range 10 {
		after, err := uuid.Parse(o.id)
		if err != nil {
			return n, err
		}
		rows, err := r.q.AuditLakeFindings(ctx, db.AuditLakeFindingsParams{EnterpriseID: r.d.EnterpriseID, AfterAt: o.at,
			AfterID: after, Until: r.x.opt.Now().Add(-signalLag), Lim: int32(r.x.opt.Batch)}) // #nosec G115 -- Batch is set in code (default 10,000), never from a request
		if err != nil || len(rows) == 0 {
			return n, err
		}
		rs := make([]findingRow, len(rows))
		for i, f := range rows {
			fr := findingRow{ID: f.ID.String(), RaisedAt: f.RaisedAt, FirstAt: f.FirstAt, LastAt: f.LastAt,
				EnterpriseID: r.d.EnterpriseID.String(), Enterprise: r.d.Slug, RuleID: f.RuleID, Severity: f.Severity,
				Mode: f.Mode, State: f.State, Response: f.Response, GroupKey: f.GroupKey, PrincipalID: idString(f.PrincipalID),
				PrincipalKind: f.PrincipalKind, Principal: strp(f.PrincipalLogin), OnBehalfOf: idString(f.OnBehalfOf),
				OnBehalf: strp(f.OnBehalfLogin), CredentialID: idString(f.CredentialID), OrgID: idString(f.OrgID),
				Org: f.OrgLogin, Run: f.Run, SourceIP: strp(f.SourceIp), Count: f.Count}
			if len(f.Evidence) > 0 && string(f.Evidence) != "null" {
				fr.Evidence = strp(string(f.Evidence))
			}
			for _, p := range []string{fr.PrincipalID, fr.OnBehalfOf} {
				if p != "" && r.shredded[p] {
					fr.forget(p)
				}
			}
			rs[i] = fr
		}
		sc, err := arrowSchema(o.tbl)
		if err != nil {
			return n, err
		}
		rec, err := grecord(sc, findingCols, rs)
		if err != nil {
			return n, err
		}
		last := rows[len(rows)-1]
		if o.tbl, err = appendRecord(ctx, o.tbl, rec, summary(last.RaisedAt, last.ID.String()), func() {
			o.pendingAt, o.pendingID = last.RaisedAt, last.ID.String()
		}); err != nil {
			return n, err
		}
		n += len(rows)
		if len(rows) < r.x.opt.Batch {
			break
		}
	}
	return n, nil
}

func rewriteFindings(ctx context.Context, tbl *table.Table, subject, shred uuid.UUID) (*table.Table, error) {
	s := subject.String()
	filter := iceberg.NewOr(iceberg.EqualTo(iceberg.Reference("principal_id"), s), iceberg.EqualTo(iceberg.Reference("on_behalf_of"), s))
	return rewriteWith(ctx, tbl, filter, shred, func(at arrow.Table, sc *arrow.Schema) (arrow.RecordBatch, int, error) {
		rs, err := gread(at, findingCols)
		if err != nil || len(rs) == 0 {
			return nil, 0, err
		}
		for i := range rs {
			rs[i].forget(s)
		}
		rec, err := grecord(sc, findingCols, rs)
		return rec, len(rs), err
	})
}
