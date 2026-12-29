package server

// Required evidence, A4 (00713, docs/design/evidence.md decision 15): the
// required_evidence ruleset rule. Each piece it names must have, as its
// latest version, one that names the pull request's head, written by one
// of the piece's writers from the base repository, and, where the rule
// says so, signed and verified. An older version never vouches for a
// newer one: the latest is what the pull request shows. Like the other
// merge rules it refuses no write; it is read with the pull request's
// merge blockers, so nothing goes stale.

import (
	"context"
	"crypto/ecdsa"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

// requiredPiece is a piece of evidence as the rule reads it: its latest
// version, who wrote it, and whether from the base repo.
type requiredPiece struct {
	found    bool
	e        db.Evidence
	v        db.GetEvidenceVersionRow
	fromBase bool
	writer   api.PrincipalRef
}

// evidenceReading reads each named piece once for every rule.
type evidenceReading struct {
	s      *Server
	on     evidenceOn
	pieces map[string]*requiredPiece
	keys   map[string]*ecdsa.PublicKey
	teams  map[string]map[uuid.UUID]bool
}

func (r *evidenceReading) piece(ctx context.Context, name string) (*requiredPiece, error) {
	k := strings.ToLower(name)
	if p, ok := r.pieces[k]; ok {
		return p, nil
	}
	p := &requiredPiece{}
	r.pieces[k] = p
	row, err := q(ctx).GetEvidence(ctx, db.GetEvidenceParams{IssueID: r.on.i.ID, Name: name})
	if store.NotFound(err) {
		return p, nil
	}
	if err != nil {
		return nil, internalError(err)
	}
	v, err := q(ctx).GetEvidenceVersion(ctx, db.GetEvidenceVersionParams{ArtifactID: row.Evidence.ID, Version: row.Evidence.LatestVersion})
	if err != nil {
		return nil, internalError(err)
	}
	p.found, p.e, p.v = true, row.Evidence, v
	if p.fromBase, err = q(ctx).EvidenceFromBase(ctx, v.ID); err != nil {
		return nil, internalError(err)
	}
	if v.WriterID != nil {
		by, err := refs(ctx, []uuid.UUID{*v.WriterID})
		if err != nil {
			return nil, internalError(err)
		}
		p.writer = by[*v.WriterID]
	}
	if v.Signed && r.keys == nil {
		if r.keys, err = evidenceKeys(ctx, []db.GetEvidenceVersionRow{v}); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// team are the members of a team of the repo's org, and of the teams
// below it, by slug.
func (r *evidenceReading) team(ctx context.Context, slug string) (map[uuid.UUID]bool, error) {
	k := strings.ToLower(slug)
	if m, ok := r.teams[k]; ok {
		return m, nil
	}
	m := map[uuid.UUID]bool{}
	r.teams[k] = m
	tid, err := q(ctx).RepoTeam(ctx, db.RepoTeamParams{RepoID: r.on.sc.rid, Slug: slug})
	if err != nil {
		return nil, internalError(err)
	}
	if tid == "" {
		return m, nil
	}
	ms, err := q(ctx).RepoTeamMembers(ctx, db.RepoTeamMembersParams{RepoID: r.on.sc.rid, TeamID: uuid.MustParse(tid)})
	if err != nil {
		return nil, internalError(err)
	}
	for _, id := range ms {
		m[id] = true
	}
	return m, nil
}

// wroteIt says one of ws wrote p's latest version.
func (r *evidenceReading) wroteIt(ctx context.Context, p *requiredPiece, ws []rules.EvidenceWriter) (bool, error) {
	if p.v.WriterID == nil || p.writer.Login == "" {
		return false, nil
	}
	for _, w := range ws {
		switch w.Kind {
		case rules.WriterTeam:
			m, err := r.team(ctx, w.Name)
			if err != nil {
				return false, err
			}
			if m[*p.v.WriterID] {
				return true, nil
			}
		default:
			if string(p.writer.Kind) == w.Kind && strings.EqualFold(p.writer.Login, w.Name) && p.writer.Imported == (api.ImportedAccount{}) {
				return true, nil
			}
		}
	}
	return false, nil
}

// missing is why req isn't met on the head, or "" when it is.
func (r *evidenceReading) missing(ctx context.Context, req rules.EvidenceRequirement) (api.MissingEvidence, error) {
	out := api.MissingEvidence{Name: req.Name, Signed: req.Signed}
	p, err := r.piece(ctx, req.Name)
	if err != nil {
		return out, err
	}
	if !p.found {
		out.Reason = api.EvidenceMissing
		return out, nil
	}
	out.Number, out.Version = int(p.e.Number), int(p.v.Version)
	if p.v.CommitSha == nil || r.on.head == "" || *p.v.CommitSha != r.on.head {
		out.Reason = api.EvidenceOutdated
		return out, nil
	}
	ok, err := r.wroteIt(ctx, p, req.Writers)
	if err != nil {
		return out, err
	}
	if !ok || !p.fromBase {
		out.Reason = api.EvidenceWrongWriter
		return out, nil
	}
	if !req.Signed {
		return api.MissingEvidence{}, nil
	}
	switch sig := evidenceSignature(r.on, p.e, p.v, r.keys); {
	case sig.State == api.SignaturePending || sig.State == api.SignatureFailed:
		out.Reason = api.EvidencePending
	case sig.State == api.SignatureUnsigned:
		out.Reason = api.EvidenceUnsigned
	case !sig.Verified:
		out.Reason = api.EvidenceUnverified
	default:
		return api.MissingEvidence{}, nil
	}
	return out, nil
}

// evidenceWords say what a missing piece needs.
var evidenceWords = map[api.MissingEvidenceReason]string{
	api.EvidenceMissing:     "missing",
	api.EvidenceOutdated:    "not on the head",
	api.EvidenceWrongWriter: "not written by one of its writers from this repository",
	api.EvidencePending:     "waiting for its signature",
	api.EvidenceUnsigned:    "not signed",
	api.EvidenceUnverified:  "its signature doesn't verify",
}

// evidenceBlockers are the required_evidence rules' blockers of a pull
// request at head: one a rule, naming each piece it still needs and why.
func (s *Server) evidenceBlockers(ctx context.Context, sc scope, i db.Issue, head string, ers []rules.EvidenceRule) ([]api.MergeBlocker, error) {
	r := &evidenceReading{s: s, on: evidenceOn{sc: sc, i: i, head: head}, pieces: map[string]*requiredPiece{},
		teams: map[string]map[uuid.UUID]bool{}}
	var out []api.MergeBlocker
	for _, er := range ers {
		var need []api.MissingEvidence
		var words []string
		for _, req := range er.Params.Evidence {
			m, err := r.missing(ctx, req)
			if err != nil {
				return nil, err
			}
			if m.Reason == "" {
				continue
			}
			need = append(need, m)
			words = append(words, fmt.Sprintf("%s (%s)", req.Name, evidenceWords[m.Reason]))
		}
		if len(need) == 0 {
			continue
		}
		out = append(out, api.MergeBlocker{Kind: api.BlockerEvidence, Ruleset: er.Ruleset, RulesetId: uuid.MustParse(er.RulesetID),
			Evaluate: er.Evaluate, Bypassed: er.Bypassed, Evidence: need,
			Message: "Required evidence: " + strings.Join(words, "; ") + "."})
	}
	return out, nil
}
