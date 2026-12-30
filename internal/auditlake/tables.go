package auditlake

import (
	"fmt"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/iceberg-go"
)

// The tables beside audit_events (00850).
const (
	SignalsTable  = "signals"
	FindingsTable = "security_findings"
)

// Tables are every table an export may have, audit_events first.
var Tables = []string{Table, SignalsTable, FindingsTable}

// kind is a generic column's type.
type kind int

const (
	kString kind = iota
	kLong
	kTime
	kBool
)

// gcol is a column of a table of rows R. Its value in a row is a pointer
// to the row's field: *string, *int64, *time.Time or *bool, or the same
// behind another pointer for an optional column (nil: null).
type gcol[R any] struct {
	name     string
	kind     kind
	required bool
	doc      string
	str      func(*R) *string
	optStr   func(*R) **string
	long     func(*R) *int64
	optLong  func(*R) **int64
	ts       func(*R) *time.Time
	boolean  func(*R) *bool
}

func str[R any](name string, required bool, doc string, f func(*R) *string) gcol[R] {
	return gcol[R]{name: name, kind: kString, required: required, doc: doc, str: f}
}

func optStr[R any](name, doc string, f func(*R) **string) gcol[R] {
	return gcol[R]{name: name, kind: kString, doc: doc, optStr: f}
}

func long[R any](name string, required bool, doc string, f func(*R) *int64) gcol[R] {
	return gcol[R]{name: name, kind: kLong, required: required, doc: doc, long: f}
}

func optLong[R any](name, doc string, f func(*R) **int64) gcol[R] {
	return gcol[R]{name: name, kind: kLong, doc: doc, optLong: f}
}

func tstamp[R any](name string, required bool, doc string, f func(*R) *time.Time) gcol[R] {
	return gcol[R]{name: name, kind: kTime, required: required, doc: doc, ts: f}
}

func boolean[R any](name string, required bool, doc string, f func(*R) *bool) gcol[R] {
	return gcol[R]{name: name, kind: kBool, required: required, doc: doc, boolean: f}
}

// gschema is the schema of cols, their ids from 1 in order. A column is
// only ever added at the end, so ids never move.
func gschema[R any](cols []gcol[R]) *iceberg.Schema {
	fields := make([]iceberg.NestedField, len(cols))
	for i, c := range cols {
		var t iceberg.Type
		switch c.kind {
		case kString:
			t = iceberg.PrimitiveTypes.String
		case kLong:
			t = iceberg.PrimitiveTypes.Int64
		case kTime:
			t = iceberg.PrimitiveTypes.TimestampTz
		case kBool:
			t = iceberg.PrimitiveTypes.Bool
		}
		fields[i] = iceberg.NestedField{ID: i + 1, Name: c.name, Type: t, Required: c.required, Doc: c.doc}
	}
	return iceberg.NewSchema(0, fields...)
}

// grecord builds rs as a record of schema sc.
func grecord[R any](sc *arrow.Schema, cols []gcol[R], rs []R) (arrow.RecordBatch, error) {
	b := array.NewRecordBuilder(memory.DefaultAllocator, sc)
	defer b.Release()
	byName := map[string]gcol[R]{}
	for _, c := range cols {
		byName[c.name] = c
	}
	for i, f := range sc.Fields() {
		fb := b.Field(i)
		c, ok := byName[f.Name]
		if !ok {
			fb.AppendNulls(len(rs)) // a column added later
			continue
		}
		var bad bool
		switch c.kind {
		case kString:
			bb, ok := fb.(*array.StringBuilder)
			bad = !ok
			for k := range rs {
				switch {
				case bad:
				case c.str != nil:
					bb.Append(*c.str(&rs[k]))
				case *c.optStr(&rs[k]) == nil:
					bb.AppendNull()
				default:
					bb.Append(**c.optStr(&rs[k]))
				}
			}
		case kLong:
			bb, ok := fb.(*array.Int64Builder)
			bad = !ok
			for k := range rs {
				switch {
				case bad:
				case c.long != nil:
					bb.Append(*c.long(&rs[k]))
				case *c.optLong(&rs[k]) == nil:
					bb.AppendNull()
				default:
					bb.Append(**c.optLong(&rs[k]))
				}
			}
		case kTime:
			bb, ok := fb.(*array.TimestampBuilder)
			bad = !ok
			for k := range rs {
				if !bad {
					if t := *c.ts(&rs[k]); t.IsZero() && !c.required {
						bb.AppendNull()
					} else {
						bb.Append(arrow.Timestamp(t.UnixMicro()))
					}
				}
			}
		case kBool:
			bb, ok := fb.(*array.BooleanBuilder)
			bad = !ok
			for k := range rs {
				if !bad {
					bb.Append(*c.boolean(&rs[k]))
				}
			}
		}
		if bad {
			return nil, fmt.Errorf("%s is %s", f.Name, f.Type)
		}
	}
	return b.NewRecordBatch(), nil
}

// gread reads a table's rows back.
func gread[R any](t arrow.Table, cols []gcol[R]) ([]R, error) {
	byName := map[string]gcol[R]{}
	for _, c := range cols {
		byName[c.name] = c
	}
	var out []R
	tr := array.NewTableReader(t, 4096)
	defer tr.Release()
	for tr.Next() {
		rec := tr.RecordBatch()
		base := len(out)
		out = append(out, make([]R, rec.NumRows())...)
		for i, f := range rec.Schema().Fields() {
			c, ok := byName[f.Name]
			if !ok {
				continue
			}
			col := rec.Column(i)
			for k := range int(rec.NumRows()) {
				r := &out[base+k]
				null := col.IsNull(k)
				switch a := col.(type) {
				case *array.String:
					switch {
					case c.str != nil:
						*c.str(r) = strings.Clone(a.Value(k))
					case c.optStr != nil && !null:
						v := strings.Clone(a.Value(k))
						*c.optStr(r) = &v
					}
				case *array.Int64:
					switch {
					case c.long != nil:
						*c.long(r) = a.Value(k)
					case c.optLong != nil && !null:
						v := a.Value(k)
						*c.optLong(r) = &v
					}
				case *array.Timestamp:
					if c.ts != nil && !null {
						*c.ts(r) = time.UnixMicro(int64(a.Value(k))).UTC()
					}
				case *array.Boolean:
					if c.boolean != nil {
						*c.boolean(r) = a.Value(k)
					}
				default:
					return nil, fmt.Errorf("column %s is %s", f.Name, f.Type)
				}
			}
		}
	}
	return out, tr.Err()
}

// ---- signals ----

// signalRow is a security signal as the signals table holds it. A nil
// optional field is one never set, or shredded (shredded true).
type signalRow struct {
	ID                                int64
	At, RecordedAt                    time.Time
	EnterpriseID, Enterprise, Class   string
	Outcome, OrgID, Org, RepoID, Repo string
	PrincipalID, PrincipalKind        string
	Principal                         *string
	OnBehalfOf                        string
	OnBehalf                          *string
	CredentialID, Run, RequestID      string
	SourceIP                          *string
	ASN                               *int64
	Country, City, UserAgent, Detail  *string
	Shredded                          bool
}

// forget takes subject's personal data out of r, if r is about them.
func (r *signalRow) forget(subject string) bool {
	if r.PrincipalID != subject && r.OnBehalfOf != subject {
		return false
	}
	r.Principal, r.OnBehalf, r.SourceIP, r.ASN, r.Country, r.City, r.UserAgent, r.Detail = nil, nil, nil, nil, nil, nil, nil, nil
	r.Shredded = true
	return true
}

var signalCols = []gcol[signalRow]{
	long("id", true, "The signal's id in the signals database.", func(r *signalRow) *int64 { return &r.ID }),
	tstamp("at", true, "When it happened.", func(r *signalRow) *time.Time { return &r.At }),
	tstamp("recorded_at", true, "When it was written; the export goes by this and id.", func(r *signalRow) *time.Time { return &r.RecordedAt }),
	str("enterprise_id", true, "", func(r *signalRow) *string { return &r.EnterpriseID }),
	str("enterprise", false, "The enterprise's slug.", func(r *signalRow) *string { return &r.Enterprise }),
	str("class", true, "git.access, git.refused, lfs.download, registry.pull, archive.download, api.refused, credential.use, ...",
		func(r *signalRow) *string { return &r.Class }),
	str("outcome", false, "allowed, refused or error.", func(r *signalRow) *string { return &r.Outcome }),
	str("org_id", false, "", func(r *signalRow) *string { return &r.OrgID }),
	str("org", false, "", func(r *signalRow) *string { return &r.Org }),
	str("repo_id", false, "", func(r *signalRow) *string { return &r.RepoID }),
	str("repo", false, "owner/name.", func(r *signalRow) *string { return &r.Repo }),
	str("principal_id", false, "", func(r *signalRow) *string { return &r.PrincipalID }),
	str("principal_kind", false, "user, agent, bot, ...", func(r *signalRow) *string { return &r.PrincipalKind }),
	optStr("principal", "The principal's login; null once shredded.", func(r *signalRow) **string { return &r.Principal }),
	str("on_behalf_of", false, "The human an agent acted for.", func(r *signalRow) *string { return &r.OnBehalfOf }),
	optStr("on_behalf", "", func(r *signalRow) **string { return &r.OnBehalf }),
	str("credential_id", false, "", func(r *signalRow) *string { return &r.CredentialID }),
	str("run", false, "An Actions run, for a job's token.", func(r *signalRow) *string { return &r.Run }),
	str("request_id", false, "", func(r *signalRow) *string { return &r.RequestID }),
	optStr("source_ip", "", func(r *signalRow) **string { return &r.SourceIP }),
	optLong("asn", "", func(r *signalRow) **int64 { return &r.ASN }),
	optStr("country", "", func(r *signalRow) **string { return &r.Country }),
	optStr("city", "", func(r *signalRow) **string { return &r.City }),
	optStr("user_agent", "", func(r *signalRow) **string { return &r.UserAgent }),
	optStr("detail", "JSON.", func(r *signalRow) **string { return &r.Detail }),
	boolean("shredded", true, "The people's data was taken out: a shred.", func(r *signalRow) *bool { return &r.Shredded }),
}

// SignalsSchema is the signals table's schema.
func SignalsSchema() *iceberg.Schema { return gschema(signalCols) }

// ---- findings ----

// findingRow is a security finding, as raised.
type findingRow struct {
	ID                            string
	RaisedAt, FirstAt, LastAt     time.Time
	EnterpriseID, Enterprise      string
	RuleID, Severity, Mode, State string
	Response, GroupKey            string
	PrincipalID, PrincipalKind    string
	Principal                     *string
	OnBehalfOf                    string
	OnBehalf                      *string
	CredentialID, OrgID, Org, Run string
	SourceIP                      *string
	Count                         int64
	Evidence                      *string
	Shredded                      bool
}

func (r *findingRow) forget(subject string) bool {
	if r.PrincipalID != subject && r.OnBehalfOf != subject {
		return false
	}
	r.Principal, r.OnBehalf, r.SourceIP, r.Evidence = nil, nil, nil, nil
	r.Shredded = true
	return true
}

var findingCols = []gcol[findingRow]{
	str("id", true, "", func(r *findingRow) *string { return &r.ID }),
	tstamp("raised_at", true, "", func(r *findingRow) *time.Time { return &r.RaisedAt }),
	tstamp("first_at", false, "The first signal's time.", func(r *findingRow) *time.Time { return &r.FirstAt }),
	tstamp("last_at", false, "The last signal's time, when raised.", func(r *findingRow) *time.Time { return &r.LastAt }),
	str("enterprise_id", true, "", func(r *findingRow) *string { return &r.EnterpriseID }),
	str("enterprise", false, "", func(r *findingRow) *string { return &r.Enterprise }),
	str("rule_id", true, "", func(r *findingRow) *string { return &r.RuleID }),
	str("severity", false, "", func(r *findingRow) *string { return &r.Severity }),
	str("mode", false, "", func(r *findingRow) *string { return &r.Mode }),
	str("state", false, "As raised; the API has the state now.", func(r *findingRow) *string { return &r.State }),
	str("response", false, "", func(r *findingRow) *string { return &r.Response }),
	str("group_key", false, "", func(r *findingRow) *string { return &r.GroupKey }),
	str("principal_id", false, "", func(r *findingRow) *string { return &r.PrincipalID }),
	str("principal_kind", false, "", func(r *findingRow) *string { return &r.PrincipalKind }),
	optStr("principal", "Null once shredded.", func(r *findingRow) **string { return &r.Principal }),
	str("on_behalf_of", false, "", func(r *findingRow) *string { return &r.OnBehalfOf }),
	optStr("on_behalf", "", func(r *findingRow) **string { return &r.OnBehalf }),
	str("credential_id", false, "", func(r *findingRow) *string { return &r.CredentialID }),
	str("org_id", false, "", func(r *findingRow) *string { return &r.OrgID }),
	str("org", false, "", func(r *findingRow) *string { return &r.Org }),
	str("run", false, "", func(r *findingRow) *string { return &r.Run }),
	optStr("source_ip", "", func(r *findingRow) **string { return &r.SourceIP }),
	long("count", false, "How many signals it is of.", func(r *findingRow) *int64 { return &r.Count }),
	optStr("evidence", "JSON; null once shredded.", func(r *findingRow) **string { return &r.Evidence }),
	boolean("shredded", true, "", func(r *findingRow) *bool { return &r.Shredded }),
}

// FindingsSchema is the findings table's schema.
func FindingsSchema() *iceberg.Schema { return gschema(findingCols) }
