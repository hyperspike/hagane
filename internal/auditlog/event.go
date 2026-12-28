// Package auditlog moves Hagane's audit log out of the database: it
// renders records as the API's AuditEvent (JSON lines or CSV), and its
// Worker anchors each enterprise's hash chain in object storage, delivers
// records to SIEM streams, and removes records past their retention. The
// chain, its anchors and the rules for removal live in the database
// (migrations 00018 and 00020); the worker only carries them out.
package auditlog

import (
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/store/db"
)

// Row is an audit record as the store's queries return it.
type Row = db.ListAuditLogRow

func optUUID(id *uuid.UUID) uuid.UUID {
	if id == nil {
		return uuid.Nil
	}
	return *id
}

// Event is r as the API shows it.
func Event(r Row) api.AuditEvent {
	e := api.AuditEvent{Seq: r.Seq, At: r.At, Event: r.Event, Operation: r.Operation, ActorId: optUUID(r.ActorID),
		Actor: r.ActorLogin, ActorKind: r.ActorKind, OnBehalfOf: r.OnBehalfLogin, CredentialId: optUUID(r.CredentialID),
		Resource: r.Resource, Org: r.OrgLogin, ApprovalId: optUUID(r.ApprovalID), ApprovedBy: r.ApprovedByLogin,
		SourceIp: r.SourceIp, UserAgent: r.UserAgent, Run: r.Run, Detail: map[string]any{}, Hash: hex.EncodeToString(r.Hash),
		PrevHash: hex.EncodeToString(r.PrevHash)}
	_ = json.Unmarshal(r.Detail, &e.Detail)
	return e
}

// EventOf is r as the API shows it, with what Reveal said of it.
func EventOf(r Row, rv Revealed) api.AuditEvent {
	e := Event(r)
	for _, s := range rv.Shredded {
		e.Shredded = append(e.Shredded, api.AuditEventShredded(s))
	}
	return e
}

// WriteJSONLines writes each record as one JSON object per line.
func WriteJSONLines(w io.Writer, rows []Row, rv []Revealed) error {
	enc := json.NewEncoder(w)
	for i, r := range rows {
		if err := enc.Encode(EventOf(r, rv[i])); err != nil {
			return err
		}
	}
	return nil
}

// CSVHeader is the CSV export's header row.
var CSVHeader = []string{"seq", "at", "event", "operation", "actor", "actor_id", "actor_kind", "on_behalf_of",
	"credential_id", "resource", "org", "approval_id", "approved_by", "source_ip", "user_agent", "detail", "hash",
	"prev_hash", "run", "shredded"}

// cell keeps a spreadsheet from reading a value as a formula: an actor
// controls its user agent, and an auditor opens the export in Excel.
func cell(s string) string {
	if s != "" && strings.ContainsRune("=+-@\t\r", rune(s[0])) {
		return "'" + s
	}
	return s
}

func idCell(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

// WriteCSV writes the header and one row per record.
func WriteCSV(w io.Writer, rows []Row, rv []Revealed) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(CSVHeader); err != nil {
		return err
	}
	for i, r := range rows {
		e := EventOf(r, rv[i])
		detail, _ := json.Marshal(e.Detail)
		if err := cw.Write([]string{strconv.FormatInt(e.Seq, 10), e.At.UTC().Format(time.RFC3339Nano), cell(e.Event),
			cell(e.Operation), cell(e.Actor), idCell(e.ActorId), cell(e.ActorKind), cell(e.OnBehalfOf),
			idCell(e.CredentialId), cell(e.Resource), cell(e.Org), idCell(e.ApprovalId), cell(e.ApprovedBy),
			cell(e.SourceIp), cell(e.UserAgent), cell(string(detail)), e.Hash, e.PrevHash, cell(e.Run),
			shreddedCell(e.Shredded)}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

func shreddedCell(s []api.AuditEventShredded) string {
	out := make([]string, len(s))
	for i, r := range s {
		out[i] = string(r)
	}
	return strings.Join(out, ",")
}
