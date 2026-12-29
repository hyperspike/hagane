package attest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Evidence (docs/design/evidence.md decision 14): a version of a piece of
// evidence on an issue or pull request, signed with the attestations key.
// The statement's one subject is the version's body by its SHA-256, or a
// link's URL by the SHA-256 of its bytes; the predicate says what Hagane's
// own records say of it.

// EvidencePredicateType is the predicate type of a signed version.
const EvidencePredicateType = "https://hagane.dev/evidence/v1"

// EvidencePredicate is what a signed version's statement says of it, all
// from Hagane's records of the request that wrote it, never from the
// request itself.
type EvidencePredicate struct {
	// Instance is the Hagane that signed it: its base URL.
	Instance   string        `json:"instance"`
	Repository EvidenceRepo  `json:"repository"`
	Issue      EvidenceIssue `json:"issue"`
	Artifact   EvidenceItem  `json:"artifact"`
	Version    EvidenceVer   `json:"version"`
	// Commit is the commit the version names, if any.
	Commit     string        `json:"commit,omitempty"`
	Writer     *Who          `json:"writer,omitempty"`
	OnBehalfOf *Who          `json:"on_behalf_of,omitempty"`
	Run        *EvidenceRun  `json:"run,omitempty"`
	Job        *EvidenceJob  `json:"job,omitempty"`
	AgentTask  *EvidenceTask `json:"agent_task,omitempty"`
	// ByAgent says an agent wrote it: its own token, a WAG grant, or a job
	// of an agent's run.
	ByAgent bool `json:"by_agent"`
}

// EvidenceRepo is the repository, by id and by its name when it was signed.
type EvidenceRepo struct {
	ID    string `json:"id"`
	Owner string `json:"owner"`
	Name  string `json:"name"`
}

// EvidenceIssue is the issue or pull request (kind "pull").
type EvidenceIssue struct {
	ID     string `json:"id"`
	Number int64  `json:"number"`
	Kind   string `json:"kind"`
}

// EvidenceItem is the piece of evidence.
type EvidenceItem struct {
	ID     string `json:"id"`
	Number int64  `json:"number"`
	Name   string `json:"name"`
	Type   string `json:"type"`
}

// EvidenceVer is the version.
type EvidenceVer struct {
	ID           string    `json:"id"`
	Number       int64     `json:"number"`
	CreatedAt    time.Time `json:"created_at"`
	RestoredFrom int64     `json:"restored_from,omitempty"`
	// Size is the body's bytes; 0 for a link.
	Size int64 `json:"size"`
	// URL is a link's, whose subject is its SHA-256.
	URL string `json:"url,omitempty"`
}

// EvidenceRun is the Actions run whose job's token, or agent task's, wrote it.
type EvidenceRun struct {
	ID       int64  `json:"id,omitempty"`
	Number   int64  `json:"number"`
	Workflow string `json:"workflow,omitempty"`
}

// EvidenceJob is the job whose token wrote it.
type EvidenceJob struct {
	ID   int64  `json:"id,omitempty"`
	Name string `json:"name"`
}

// EvidenceTask is the agent task whose token wrote it.
type EvidenceTask struct {
	ID     string `json:"id,omitempty"`
	Number int64  `json:"number"`
}

// EvidenceSubject is the subject's name for a version: where it is, as the
// API names it (owner/repo/issues/7/artifacts/1/versions/2).
func EvidenceSubject(p *EvidencePredicate) string {
	kind := "issues"
	if p.Issue.Kind == "pull" {
		kind = "pulls"
	}
	return fmt.Sprintf("%s/%s/%s/%d/artifacts/%d/versions/%d", p.Repository.Owner, p.Repository.Name, kind, p.Issue.Number,
		p.Artifact.Number, p.Version.Number)
}

// ContentDigest is "sha256:<hex>" of b: a body, or a link's URL.
func ContentDigest(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// NewEvidenceStatement is the statement about a version whose body (or a
// link's URL) has digest ("sha256:<hex>").
func NewEvidenceStatement(p *EvidencePredicate, digest string) ([]byte, error) {
	return NewStatement(EvidenceSubject(p), digest, EvidencePredicateType, p)
}

// EvidenceStatement is st's predicate, if st is a signed version's.
func EvidenceStatement(st *Statement) (*EvidencePredicate, string, error) {
	if st == nil || st.PredicateType != EvidencePredicateType {
		return nil, "", errors.New("attest: not an evidence statement")
	}
	if len(st.Subject) != 1 || len(st.Subject[0].Digest["sha256"]) != 64 {
		return nil, "", errors.New("attest: an evidence statement has one sha256 subject")
	}
	var p EvidencePredicate
	if err := json.Unmarshal(st.Predicate, &p); err != nil {
		return nil, "", fmt.Errorf("attest: the evidence predicate: %w", err)
	}
	return &p, "sha256:" + st.Subject[0].Digest["sha256"], nil
}

// EvidenceWant is what a verifier knows of a version on its own, to hold a
// signature to. Zero fields aren't checked.
type EvidenceWant struct {
	// Content is the body as downloaded, or a link's URL.
	Content []byte
	// Digest is the content's ("sha256:<hex>"), for one who has it and
	// not the content.
	Digest string
	// RepoID, or else Owner and Name (case ignored), is the repository.
	RepoID, Owner, Name string
	Issue               int64
	Artifact            int64
	Version             int64
	// VersionID is the version's id, which Hagane knows and a person
	// verifying offline needn't.
	VersionID string
	Commit    string
}

// CheckEvidence says how a verified statement differs from want: nil when
// it is about this content, in this repository, issue, artifact and
// version (and commit, when want names one).
func CheckEvidence(st *Statement, want EvidenceWant) (*EvidencePredicate, error) {
	p, digest, err := EvidenceStatement(st)
	if err != nil {
		return nil, err
	}
	var bad []string
	if want.Content != nil && ContentDigest(want.Content) != digest {
		bad = append(bad, "the content isn't what was signed (its sha256 differs)")
	}
	if want.Digest != "" && want.Digest != digest {
		bad = append(bad, "the content isn't what was signed (its sha256 differs)")
	}
	if p.Version.URL != "" && want.Content != nil && p.Version.URL != string(want.Content) {
		bad = append(bad, "the link's URL isn't the one signed")
	}
	if st.Subject[0].Name != EvidenceSubject(p) {
		bad = append(bad, "the subject's name isn't the predicate's version")
	}
	switch {
	case want.RepoID != "" && p.Repository.ID == want.RepoID:
	case want.Owner != "" && (!strings.EqualFold(p.Repository.Owner, want.Owner) || !strings.EqualFold(p.Repository.Name, want.Name)):
		bad = append(bad, fmt.Sprintf("it was signed for %s/%s", p.Repository.Owner, p.Repository.Name))
	case want.Owner == "" && want.RepoID != "":
		bad = append(bad, "it was signed for another repository")
	}
	if want.Issue != 0 && p.Issue.Number != want.Issue {
		bad = append(bad, fmt.Sprintf("it was signed for #%d", p.Issue.Number))
	}
	if want.Artifact != 0 && p.Artifact.Number != want.Artifact {
		bad = append(bad, fmt.Sprintf("it was signed for evidence %d", p.Artifact.Number))
	}
	if want.Version != 0 && p.Version.Number != want.Version {
		bad = append(bad, fmt.Sprintf("it was signed for version %d", p.Version.Number))
	}
	if want.VersionID != "" && p.Version.ID != want.VersionID {
		bad = append(bad, "it was signed for another version")
	}
	if want.Commit != "" && p.Commit != want.Commit {
		bad = append(bad, "it was signed for commit "+orNone(p.Commit))
	}
	if len(bad) > 0 {
		return p, errors.New("attest: " + strings.Join(bad, "; "))
	}
	return p, nil
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}
