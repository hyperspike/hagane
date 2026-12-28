package auditlake

import (
	"fmt"
	"strings"
	"time"

	"github.com/apache/arrow-go/v18/arrow"
	"github.com/apache/arrow-go/v18/arrow/array"
	"github.com/apache/arrow-go/v18/arrow/memory"
	"github.com/apache/iceberg-go"
	"github.com/apache/iceberg-go/table"
)

// row is an audit record as the table holds it. A nil personal field is
// one that was shredded.
type row struct {
	Seq                                     int64
	At                                      time.Time
	EnterpriseID, Enterprise, OrgID, Org    string
	Event, Operation, Resource, Run, Detail string
	ActorID, ActorKind                      string
	Actor                                   *string
	OnBehalfOf                              string
	OnBehalf                                *string
	CredentialID, ApprovalID, ApprovedByID  string
	ApprovedBy, SourceIP, UserAgent         *string
	Subjects                                [3]string
	Salts                                   [3]*string
	Shredded                                string
	PIIVersion                              int32
	Canonical, PrevHash, Hash               string
}

// forget takes subject's roles out of r.
func (r *row) forget(subject string) {
	roles := []string{}
	if r.Shredded != "" {
		roles = strings.Split(r.Shredded, ",")
	}
	for j, name := range [3]string{"actor", "on_behalf", "approver"} {
		if r.Subjects[j] != subject {
			continue
		}
		switch j {
		case 0:
			r.Actor, r.SourceIP, r.UserAgent = nil, nil, nil
		case 1:
			r.OnBehalf = nil
		case 2:
			r.ApprovedBy = nil
		}
		r.Salts[j] = nil
		if !strings.Contains(","+r.Shredded+",", ","+name+",") {
			roles = append(roles, name)
		}
	}
	r.Shredded = strings.Join(roles, ",")
}

// column is one of the table's columns, and where a row keeps it.
type column struct {
	name     string
	typ      iceberg.Type
	required bool
	doc      string
	str      func(*row) *string // a string column
	set      func(*row, *string)
}

func strCol(name string, required bool, doc string, f func(*row) *string) column {
	return column{name: name, typ: iceberg.PrimitiveTypes.String, required: required, doc: doc, str: f,
		set: func(r *row, v *string) {
			if p := f(r); p != nil && v != nil {
				*p = *v
			}
		}}
}

func optCol(name, doc string, f func(*row) **string) column {
	return column{name: name, typ: iceberg.PrimitiveTypes.String, doc: doc, str: func(r *row) *string { return *f(r) },
		set: func(r *row, v *string) { *f(r) = v }}
}

// columns are the table's, in order; seq, at and pii_version are typed
// apart (see record).
var columns = []column{
	strCol("enterprise_id", true, "The enterprise's id.", func(r *row) *string { return &r.EnterpriseID }),
	strCol("enterprise", false, "The enterprise's slug.", func(r *row) *string { return &r.Enterprise }),
	strCol("org_id", false, "The org the record is about, if any.", func(r *row) *string { return &r.OrgID }),
	strCol("org", false, "", func(r *row) *string { return &r.Org }),
	strCol("event", true, "The x-audit event, such as team.created.", func(r *row) *string { return &r.Event }),
	strCol("operation", false, "", func(r *row) *string { return &r.Operation }),
	strCol("resource", false, "kind:id.", func(r *row) *string { return &r.Resource }),
	strCol("run", false, "", func(r *row) *string { return &r.Run }),
	strCol("detail", false, "JSON.", func(r *row) *string { return &r.Detail }),
	strCol("actor_id", false, "", func(r *row) *string { return &r.ActorID }),
	strCol("actor_kind", false, "", func(r *row) *string { return &r.ActorKind }),
	optCol("actor", "Null once the actor's audit trail is shredded.", func(r *row) **string { return &r.Actor }),
	strCol("on_behalf_of", false, "", func(r *row) *string { return &r.OnBehalfOf }),
	optCol("on_behalf", "", func(r *row) **string { return &r.OnBehalf }),
	strCol("credential_id", false, "", func(r *row) *string { return &r.CredentialID }),
	strCol("approval_id", false, "", func(r *row) *string { return &r.ApprovalID }),
	strCol("approved_by_id", false, "", func(r *row) *string { return &r.ApprovedByID }),
	optCol("approved_by", "", func(r *row) **string { return &r.ApprovedBy }),
	optCol("source_ip", "", func(r *row) **string { return &r.SourceIP }),
	optCol("user_agent", "", func(r *row) **string { return &r.UserAgent }),
	strCol("actor_subject", false, "Whose key the actor's data is under.", func(r *row) *string { return &r.Subjects[0] }),
	strCol("on_behalf_subject", false, "", func(r *row) *string { return &r.Subjects[1] }),
	strCol("approver_subject", false, "", func(r *row) *string { return &r.Subjects[2] }),
	optCol("actor_salt", "Hex; checks the actor's commitment in canonical.", func(r *row) **string { return &r.Salts[0] }),
	optCol("on_behalf_salt", "", func(r *row) **string { return &r.Salts[1] }),
	optCol("approver_salt", "", func(r *row) **string { return &r.Salts[2] }),
	strCol("shredded", false, "The shredded roles, comma-separated.", func(r *row) *string { return &r.Shredded }),
	strCol("canonical", false, "The text the hash is of.", func(r *row) *string { return &r.Canonical }),
	strCol("prev_hash", false, "Hex.", func(r *row) *string { return &r.PrevHash }),
	strCol("hash", true, "Hex sha256(prev_hash || canonical).", func(r *row) *string { return &r.Hash }),
}

// Schema is the table's schema.
func Schema() *iceberg.Schema {
	fields := []iceberg.NestedField{
		{ID: 1, Name: "seq", Type: iceberg.PrimitiveTypes.Int64, Required: true, Doc: "The record's place in its enterprise's chain."},
		{ID: 2, Name: "at", Type: iceberg.PrimitiveTypes.TimestampTz, Required: true},
		{ID: 3, Name: "pii_version", Type: iceberg.PrimitiveTypes.Int32, Required: true,
			Doc: "1: canonical commits to the people; 0: written before crypto-shredding, chained over them."},
	}
	for i, c := range columns {
		fields = append(fields, iceberg.NestedField{ID: 4 + i, Name: c.name, Type: c.typ, Required: c.required, Doc: c.doc})
	}
	return iceberg.NewSchema(0, fields...)
}

// Spec is the partitioning: by day, and by enterprise.
func Spec(sc *iceberg.Schema) (iceberg.PartitionSpec, error) {
	return iceberg.NewPartitionSpecOpts(
		iceberg.AddPartitionFieldByName("at", "at_day", iceberg.DayTransform{}, sc, nil),
		iceberg.AddPartitionFieldByName("enterprise_id", "enterprise_id", iceberg.IdentityTransform{}, sc, nil))
}

func arrowSchema(tbl *table.Table) (*arrow.Schema, error) {
	return table.SchemaToArrowSchema(tbl.Schema(), nil, false, false)
}

// record builds rows as a record of schema sc.
func record(sc *arrow.Schema, rs []row) (arrow.RecordBatch, error) {
	b := array.NewRecordBuilder(memory.DefaultAllocator, sc)
	defer b.Release()
	byName := map[string]column{}
	for _, c := range columns {
		byName[c.name] = c
	}
	for i, f := range sc.Fields() {
		fb := b.Field(i)
		switch f.Name {
		case "seq":
			bb, ok := fb.(*array.Int64Builder)
			if !ok {
				return nil, fmt.Errorf("seq is %s", f.Type)
			}
			for _, r := range rs {
				bb.Append(r.Seq)
			}
		case "pii_version":
			bb, ok := fb.(*array.Int32Builder)
			if !ok {
				return nil, fmt.Errorf("pii_version is %s", f.Type)
			}
			for _, r := range rs {
				bb.Append(r.PIIVersion)
			}
		case "at":
			bb, ok := fb.(*array.TimestampBuilder)
			if !ok {
				return nil, fmt.Errorf("at is %s", f.Type)
			}
			for _, r := range rs {
				bb.Append(arrow.Timestamp(r.At.UnixMicro()))
			}
		default:
			c, ok := byName[f.Name]
			if !ok {
				fb.AppendNulls(len(rs)) // a column added later
				continue
			}
			bb, ok := fb.(*array.StringBuilder)
			if !ok {
				return nil, fmt.Errorf("%s is %s", f.Name, f.Type)
			}
			for i := range rs {
				if v := c.str(&rs[i]); v != nil {
					bb.Append(*v)
				} else {
					bb.AppendNull()
				}
			}
		}
	}
	return b.NewRecordBatch(), nil
}

func readerOf(rec arrow.RecordBatch) (array.RecordReader, error) {
	return array.NewRecordReader(rec.Schema(), []arrow.RecordBatch{rec})
}

// fromTable reads rows back.
func fromTable(t arrow.Table) ([]row, error) {
	byName := map[string]column{}
	for _, c := range columns {
		byName[c.name] = c
	}
	var out []row
	tr := array.NewTableReader(t, 4096)
	defer tr.Release()
	for tr.Next() {
		rec := tr.RecordBatch()
		base := len(out)
		out = append(out, make([]row, rec.NumRows())...)
		for i, f := range rec.Schema().Fields() {
			col := rec.Column(i)
			for k := range int(rec.NumRows()) {
				r := &out[base+k]
				switch a := col.(type) {
				case *array.Int64:
					if f.Name == "seq" {
						r.Seq = a.Value(k)
					}
				case *array.Int32:
					if f.Name == "pii_version" {
						r.PIIVersion = a.Value(k)
					}
				case *array.Timestamp:
					if f.Name == "at" {
						r.At = time.UnixMicro(int64(a.Value(k))).UTC()
					}
				case *array.String:
					c, ok := byName[f.Name]
					if !ok {
						continue
					}
					if a.IsNull(k) {
						c.set(r, nil)
					} else {
						v := strings.Clone(a.Value(k))
						c.set(r, &v)
					}
				default:
					return nil, fmt.Errorf("column %s is %s", f.Name, f.Type)
				}
			}
		}
	}
	return out, tr.Err()
}
