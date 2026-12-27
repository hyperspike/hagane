package export

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Record is an audit record in an export's audit/records.jsonl: what it
// says, and the canonical text its hash is of (hagane_audit_canonical,
// 00018), so the copy is checked without Hagane.
type Record struct {
	Seq        int64           `json:"seq"`
	At         time.Time       `json:"at"`
	Event      string          `json:"event"`
	Operation  string          `json:"operation"`
	Actor      string          `json:"actor"`
	OnBehalfOf string          `json:"on_behalf_of"`
	Resource   string          `json:"resource"`
	ApprovedBy string          `json:"approved_by"`
	SourceIP   string          `json:"source_ip"`
	UserAgent  string          `json:"user_agent"`
	Detail     json.RawMessage `json:"detail"`
	Run        string          `json:"run"`
	Canonical  string          `json:"canonical"`
	PrevHash   string          `json:"prev_hash"`
	Hash       string          `json:"hash"`
}

// Chain is audit/chain.json: the enterprise's whole chain as Hagane
// checked it when the export read the log, and its anchors.
type Chain struct {
	Enterprise string `json:"enterprise"`
	ThroughSeq int64  `json:"through_seq"`
	Checked    int64  `json:"checked"`
	BrokenAt   *int64 `json:"broken_at"`
	LastSeq    *int64 `json:"last_seq"`
	LastHash   string `json:"last_hash"`
	Starts     []struct {
		Seq  int64  `json:"seq"`
		Hash string `json:"hash"`
	} `json:"starts"`
	Anchors []struct {
		Seq      int64     `json:"seq"`
		Hash     string    `json:"hash"`
		At       time.Time `json:"at"`
		Location string    `json:"location"`
	} `json:"anchors"`
}

// Verified is what Verify found.
type Verified struct {
	Records int64
	// Linked counts records whose predecessor is the record before them in
	// the copy, and whose link to it holds.
	Linked int64
	// Anchored counts anchors that fall on one of the org's records and
	// match it; Unanchored those that fall on other orgs' records, which
	// the copy can't check.
	Anchored, Unanchored int
	Chain                Chain
	// Problems are what's wrong, a line each; none means the copy holds.
	Problems []string
}

// Verify checks the audit log of an export unpacked in dir: that each
// record's hash is of its canonical text and its predecessor's hash, that
// what it says is what that text says, that records next to each other
// link, that anchors on its records match, and that Hagane found the
// whole chain sound when it was exported. The enterprise's other orgs'
// records aren't in the copy: the links through them rest on that last.
func Verify(dir string) (Verified, error) {
	var v Verified
	b, err := os.ReadFile(filepath.Join(dir, "audit", "chain.json"))
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(b, &v.Chain); err != nil {
		return v, fmt.Errorf("audit/chain.json: %w", err)
	}
	f, err := os.Open(filepath.Join(dir, "audit", "records.jsonl"))
	if err != nil {
		return v, err
	}
	defer f.Close()
	bad := func(format string, a ...any) { v.Problems = append(v.Problems, fmt.Sprintf(format, a...)) }
	hashes := map[int64]string{}
	var last *Record
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 64<<20)
	for n := 1; sc.Scan(); n++ {
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			return v, fmt.Errorf("audit/records.jsonl line %d: %w", n, err)
		}
		v.Records++
		prev, err1 := hex.DecodeString(r.PrevHash)
		if err1 != nil || len(prev) != sha256.Size {
			bad("record %d: its prev_hash isn't a SHA-256", r.Seq)
			continue
		}
		sum := sha256.Sum256(append(prev, r.Canonical...))
		if hex.EncodeToString(sum[:]) != r.Hash {
			bad("record %d: its hash isn't of its canonical text", r.Seq)
		}
		if p := says(r); p != "" {
			bad("record %d: %s", r.Seq, p)
		}
		if last != nil {
			switch {
			case r.Seq <= last.Seq:
				bad("record %d comes after %d", r.Seq, last.Seq)
			case r.Seq == last.Seq+1:
				if r.PrevHash != last.Hash {
					bad("record %d doesn't link to %d", r.Seq, last.Seq)
				} else {
					v.Linked++
				}
			}
		}
		if r.Seq > v.Chain.ThroughSeq {
			bad("record %d is past the export's sequence %d", r.Seq, v.Chain.ThroughSeq)
		}
		hashes[r.Seq] = r.Hash
		last = &r
	}
	if err := sc.Err(); err != nil {
		return v, err
	}
	for _, a := range v.Chain.Anchors {
		h, ok := hashes[a.Seq]
		switch {
		case !ok:
			v.Unanchored++
		case h != a.Hash:
			bad("anchor %d (%s) doesn't match record %d", a.Seq, a.Location, a.Seq)
		default:
			v.Anchored++
		}
	}
	switch {
	case v.Chain.BrokenAt != nil:
		bad("Hagane found the enterprise's chain broken at %d when it exported it", *v.Chain.BrokenAt)
	case v.Chain.LastSeq == nil || *v.Chain.LastSeq < v.Chain.ThroughSeq:
		bad("Hagane didn't check the enterprise's chain through %d when it exported it", v.Chain.ThroughSeq)
	}
	return v, nil
}

// says compares what a record says with its canonical text: the array
// hagane_audit_canonical builds.
func says(r Record) string {
	d := json.NewDecoder(bytes.NewReader([]byte(r.Canonical)))
	d.UseNumber()
	var c []any
	if err := d.Decode(&c); err != nil || len(c) < 19 {
		return "its canonical text isn't Hagane's"
	}
	str := func(i int) string {
		s, _ := c[i].(string)
		return s
	}
	if n, _ := c[1].(json.Number).Int64(); n != r.Seq {
		return "its seq isn't its canonical text's"
	}
	if us, _ := c[2].(json.Number).Int64(); us != r.At.UnixMicro() {
		return "its time isn't its canonical text's"
	}
	for _, f := range []struct {
		i         int
		got, name string
	}{{3, r.Event, "event"}, {4, r.Operation, "operation"}, {6, r.Actor, "actor"}, {9, r.OnBehalfOf, "on_behalf_of"},
		{11, r.Resource, "resource"}, {14, r.ApprovedBy, "approved_by"}, {15, r.SourceIP, "source_ip"}, {16, r.UserAgent, "user_agent"}} {
		if str(f.i) != f.got {
			return "its " + f.name + " isn't its canonical text's"
		}
	}
	if len(c) > 19 && str(19) != r.Run {
		return "its run isn't its canonical text's"
	}
	if !sameJSON(c[17], r.Detail) {
		return "its detail isn't its canonical text's"
	}
	return ""
}

func sameJSON(a any, b json.RawMessage) bool {
	var x, y any
	ab, err := json.Marshal(a)
	if err != nil || json.Unmarshal(ab, &x) != nil {
		return false
	}
	if len(b) == 0 {
		b = json.RawMessage("null")
	}
	if json.Unmarshal(b, &y) != nil {
		return false
	}
	xb, _ := json.Marshal(x)
	yb, _ := json.Marshal(y)
	return bytes.Equal(xb, yb)
}

// ErrNotVerified is Verify's report of problems, for a command's exit.
var ErrNotVerified = errors.New("the export's audit log doesn't verify")
