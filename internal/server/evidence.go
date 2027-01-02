package server

// Evidence, A1 (00650, docs/design/evidence.md): GitHub's issue and pull
// request artifacts, by another name. A piece of evidence belongs to an
// issue (a pull request is one), so the issues and pulls paths are one
// implementation; on the pulls path the number must be a pull request's.
// Row security is the issue's, so a confidential issue's evidence is as
// confidential; who may add a version (its creator, or one who can
// triage) is decided here. Every change is a new version, written with
// its provenance taken from the credential by 00650's trigger. Reads are
// agent-tainted, and on a repo that hides files from agents an agent
// reads only the versions people, it or its own runs wrote.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/hyperspike/hagane/internal/api"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
)

const (
	maxEvidencePerIssue  = 100
	maxEvidenceMarkdown  = 1 << 20
	maxEvidenceHTML      = 2 << 20
	maxEvidenceURL       = 2000
	maxEvidenceDesc      = 1000
	maxEvidenceName      = 231
	evidenceEventBody    = 64 << 10 // bodies past this are left out of events
	evidencePruneBatch   = 5000
	evidenceHTMLPolicy   = "sandbox; default-src 'none'; style-src 'unsafe-inline'; img-src data:; frame-ancestors 'self'"
	evidenceMarkdownMIME = "text/markdown; charset=utf-8"
	evidenceHTMLMIME     = "text/html; charset=utf-8"
)

var (
	// GitHub's name rules: letters, digits, combining marks, spaces, ., -
	// and _, starting with a letter or digit.
	evidenceName = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{M}\p{N} ._-]*$`)
	allDigits    = regexp.MustCompile(`^[0-9]+$`)
	commitSHA    = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
)

func markdownType(t string) bool {
	return t == string(api.ArtifactGeneric) || t == string(api.ArtifactPlan)
}

// evidenceOn is the request's issue or pull request and what it needs:
// the pull request's head, "" for an issue.
type evidenceOn struct {
	sc   scope
	i    db.Issue
	head string
}

// evidenceIssue finds {number}: on the pulls path it must be a pull request.
func (s *Server) evidenceIssue(ctx context.Context, number int64, pullPath bool) (evidenceOn, error) {
	sc := s.issueScope(ctx)
	if pullPath {
		i, p, err := s.getPull(ctx, sc, number)
		if err != nil {
			return evidenceOn{}, err
		}
		return evidenceOn{sc: sc, i: i, head: p.HeadSha}, nil
	}
	i, err := s.getIssue(ctx, sc, number)
	if err != nil {
		return evidenceOn{}, err
	}
	on := evidenceOn{sc: sc, i: i}
	if i.Kind == "pull" {
		p, err := q(ctx).GetPull(ctx, i.ID)
		if err != nil && !store.NotFound(err) {
			return on, internalError(err)
		}
		on.head = p.HeadSha
	}
	return on, nil
}

func (on evidenceOn) pull() bool { return on.i.Kind == "pull" }

func noEvidence(ref string) error {
	return problem(http.StatusNotFound, "not_found", "There is no evidence "+strconv.Quote(ref)+" here.")
}

// find is a live piece of evidence by number or by name.
func (on evidenceOn) find(ctx context.Context, ref string) (db.GetEvidenceRow, error) {
	arg := db.GetEvidenceParams{IssueID: on.i.ID, Name: ref}
	if allDigits.MatchString(ref) {
		n, err := strconv.ParseInt(ref, 10, 32)
		if err != nil || n < 1 {
			return db.GetEvidenceRow{}, noEvidence(ref)
		}
		arg.Number = int32(n)
	}
	e, err := q(ctx).GetEvidence(ctx, arg)
	if store.NotFound(err) {
		return e, noEvidence(ref)
	}
	if err != nil {
		return e, internalError(err)
	}
	return e, nil
}

// mayPublish says the caller may add a version: its creator (or the human
// an agent creator acted for), or one who can triage.
func (on evidenceOn) mayPublish(e db.Evidence) bool {
	return on.sc.triage() || on.sc.mine(e.CreatorID, e.OnBehalfOf)
}

// writable refuses a write nobody may make here now.
func (on evidenceOn) writable() error {
	if err := on.sc.writable(); err != nil {
		return err
	}
	if on.i.LockedAt != nil && !on.sc.triage() {
		return issueLocked()
	}
	return nil
}

func (s *Server) evidenceHidden(ctx context.Context, ids []uuid.UUID) (map[uuid.UUID]bool, error) {
	p := principalFrom(ctx)
	if p == nil || p.Kind == "user" || len(ids) == 0 {
		return nil, nil
	}
	got, err := q(ctx).EvidenceHidden(ctx, db.EvidenceHiddenParams{Repo: s.repoUUID(ctx), Ids: ids})
	if err != nil {
		return nil, internalError(err)
	}
	out := map[uuid.UUID]bool{}
	for _, id := range got {
		out[id] = true
	}
	return out, nil
}

func hiddenEvidence() error {
	return problem(http.StatusForbidden, "hidden_from_agents",
		"This repository hides files from agents, and this version wasn't written by a person, by you or by one of your runs: it can show them. Ask a person.")
}

// latest is a list's or a get's row as one shape.
type evidenceLatest struct {
	e           db.Evidence
	versionID   uuid.UUID
	commit, url *string
	writer      *uuid.UUID
	body        string
}

func latestOf(r db.GetEvidenceRow) evidenceLatest {
	return evidenceLatest{r.Evidence, r.VersionID, r.CommitSha, r.Url, r.WriterID, r.Body}
}

func (s *Server) evidencePage(on evidenceOn, n int32) string {
	kind := "issues"
	if on.pull() {
		kind = "pulls"
	}
	return strings.TrimSuffix(s.baseURL, "/") + "/" + on.sc.repo.Owner + "/" + on.sc.repo.Name + "/" + kind + "/" +
		strconv.FormatInt(on.i.Number, 10) + "#evidence-" + strconv.Itoa(int(n))
}

func (s *Server) evidenceAPI(ctx context.Context, on evidenceOn, rows []evidenceLatest) ([]api.IssueArtifact, error) {
	out := make([]api.IssueArtifact, 0, len(rows))
	if len(rows) == 0 {
		return out, nil
	}
	who, ids := idSet{}, make([]uuid.UUID, len(rows))
	for k, r := range rows {
		who.add(r.e.CreatorID, r.writer)
		ids[k] = r.versionID
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	hidden, err := s.evidenceHidden(ctx, ids)
	if err != nil {
		return nil, err
	}
	can := on.sc.p != nil && !on.sc.repo.Archived && on.sc.has("repo.issues.create") && (on.i.LockedAt == nil || on.sc.triage())
	for _, r := range rows {
		a := api.IssueArtifact{Id: r.e.ID, Number: int(r.e.Number), Type: api.IssueArtifactType(r.e.Type), Name: r.e.Name,
			Description: r.e.Description, Version: int(r.e.LatestVersion), Creator: refOf(by, r.e.CreatorID),
			UpdatedByActor: refOf(by, r.writer), HtmlUrl: s.evidencePage(on, r.e.Number), CreatedAt: r.e.CreatedAt, UpdatedAt: r.e.UpdatedAt}
		if r.commit != nil {
			a.CommitOid = *r.commit
			a.Outdated = on.head != "" && *r.commit != on.head
		}
		if r.url != nil {
			a.Url = *r.url
		}
		if hidden[r.versionID] {
			a.HiddenFromAgents = true
		} else {
			a.Body = r.body
		}
		mayPublish := can && on.mayPublish(r.e)
		a.ViewerCan.Publish, a.ViewerCan.Delete = mayPublish, mayPublish
		out = append(out, a)
	}
	return out, nil
}

func (s *Server) oneEvidence(ctx context.Context, on evidenceOn, r db.GetEvidenceRow) (api.IssueArtifact, error) {
	out, err := s.evidenceAPI(ctx, on, []evidenceLatest{latestOf(r)})
	if err != nil {
		return api.IssueArtifact{}, err
	}
	return out[0], nil
}

// reread is the evidence as it is now, after a write.
func (s *Server) rereadEvidence(ctx context.Context, on evidenceOn, number int32) (api.IssueArtifact, error) {
	r, err := q(ctx).GetEvidence(ctx, db.GetEvidenceParams{IssueID: on.i.ID, Number: number})
	if err != nil {
		return api.IssueArtifact{}, internalError(err)
	}
	return s.oneEvidence(ctx, on, r)
}

// --- validation ---

func checkEvidenceName(name string) error {
	n := utf8.RuneCountInString(name)
	switch {
	case n < 1 || n > maxEvidenceName || !evidenceName.MatchString(name):
		return invalid("name", "A name is 1 to 231 letters, digits, combining marks, spaces, ., - and _, starting with a letter or digit.")
	case allDigits.MatchString(name):
		return invalid("name", "A name can't be all digits: those are numbers.")
	}
	return nil
}

func checkDescription(d string) error {
	if utf8.RuneCountInString(d) > maxEvidenceDesc {
		return invalid("description", "A description is at most 1,000 characters.")
	}
	return nil
}

// content is what a version of type typ holds: its body, or a link's URL.
type evidenceContent struct {
	body, url *string
}

func checkContent(typ string, body, link *string) (evidenceContent, error) {
	if typ == string(api.ArtifactLink) {
		if body != nil && *body != "" {
			return evidenceContent{}, invalid("body", "A link has a url, and no body.")
		}
		if link == nil || *link == "" {
			return evidenceContent{}, invalid("url", "A link needs its url.")
		}
		u, err := url.Parse(*link)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || len(*link) > maxEvidenceURL {
			return evidenceContent{}, invalid("url", "A link's url is http or https, at most 2,000 characters.")
		}
		return evidenceContent{url: link}, nil
	}
	if link != nil && *link != "" {
		return evidenceContent{}, invalid("url", "Only a link has a url.")
	}
	if body == nil || strings.TrimSpace(*body) == "" {
		return evidenceContent{}, invalid("body", "The body is blank.")
	}
	limit, what := maxEvidenceMarkdown, "Markdown is at most 1 MiB."
	if typ == string(api.ArtifactEmbeddedHtml) {
		limit, what = maxEvidenceHTML, "HTML is at most 2 MiB."
	}
	if len(*body) > limit {
		return evidenceContent{}, invalid("body", what)
	}
	if !utf8.ValidString(*body) || strings.ContainsRune(*body, 0) {
		return evidenceContent{}, invalid("body", "The body is UTF-8 text, with no NUL.")
	}
	return evidenceContent{body: body}, nil
}

// commitFor is the commit a version names: the one asked for, which the
// repo must have, or on a pull request the head when none is.
func (s *Server) commitFor(ctx context.Context, on evidenceOn, asked string) (*string, error) {
	if asked == "" {
		if on.head == "" {
			return nil, nil
		}
		h := on.head
		return &h, nil
	}
	c := strings.ToLower(asked)
	if !commitSHA.MatchString(c) {
		return nil, invalid("commit_oid", "A commit is named by its full SHA.")
	}
	if c == on.head {
		return &c, nil
	}
	got, ok, err := s.git.ResolveCommit(ctx, on.sc.repo.key(), c)
	if err != nil {
		return nil, gitError(err)
	}
	if !ok || got != c {
		return nil, invalid("commit_oid", "The repository has no commit "+c+".")
	}
	return &c, nil
}

// writeVersion adds version n of e, and makes it the latest.
func (s *Server) writeVersion(ctx context.Context, on evidenceOn, e db.Evidence, n int32, c evidenceContent, commit *string,
	restored *int32, sign bool) (db.InsertEvidenceVersionRow, error) {
	var bodyID *uuid.UUID
	if c.body != nil {
		if err := s.repoStorageFull(ctx, on.sc.rid, int64(len(*c.body))); err != nil {
			return db.InsertEvidenceVersionRow{}, err
		}
		sum := sha256.Sum256([]byte(*c.body))
		id, err := q(ctx).PutEvidenceBody(ctx, db.PutEvidenceBodyParams{ArtifactID: e.ID, RepoID: on.sc.rid, IssueID: on.i.ID,
			Sha256: hex.EncodeToString(sum[:]), Size: int64(len(*c.body)), Content: *c.body})
		if err != nil {
			return db.InsertEvidenceVersionRow{}, internalError(err)
		}
		bodyID = &id
	}
	_, behalf := on.sc.actor()
	v, err := q(ctx).InsertEvidenceVersion(ctx, db.InsertEvidenceVersionParams{ArtifactID: e.ID, RepoID: on.sc.rid, IssueID: on.i.ID,
		Version: n, BodyID: bodyID, Url: c.url, CommitSha: commit, RestoredFrom: restored, OnBehalfOf: behalf, At: s.now(), Sign: sign})
	if err != nil {
		return v, internalError(err)
	}
	if v.ToSign {
		id := v.ID
		afterCommit(ctx, func() { s.signEvidenceNow(context.Background(), id) })
	}
	if err := q(ctx).SetEvidenceLatest(ctx, db.SetEvidenceLatestParams{ID: e.ID, Version: n, At: s.now()}); err != nil {
		return v, internalError(err)
	}
	if c.body != nil && markdownType(e.Type) {
		if err := s.setEvidenceAttachments(ctx, v.ID, *c.body); err != nil {
			return v, err
		}
	}
	return v, nil
}

func (s *Server) setEvidenceAttachments(ctx context.Context, version uuid.UUID, body string) error {
	named := attachmentsNamed(body)
	if len(named) == 0 {
		return nil
	}
	if len(named) > maxAttachmentsPerPost {
		return problem(http.StatusBadRequest, "too_many_attachments", "A text links to at most "+strconv.Itoa(maxAttachmentsPerPost)+" attachments.")
	}
	seen, err := q(ctx).SeenAttachments(ctx, db.SeenAttachmentsParams{RepoID: s.repoUUID(ctx), Ids: named})
	if err != nil {
		return internalError(err)
	}
	if err := q(ctx).SetEvidenceAttachments(ctx, db.SetEvidenceAttachmentsParams{VersionID: version, Named: named, Seen: seen}); err != nil {
		return internalError(err)
	}
	return nil
}

// --- events and audit ---

// evidenceEvent queues issue.evidence.<action> (pull.evidence.<action> on
// a pull request): the issue, and the evidence as it is now, its body left
// out when it is large.
func evidenceEvent(ctx context.Context, on evidenceOn, action string, a api.IssueArtifact, version int) {
	if len(a.Body) > evidenceEventBody || a.Type == api.ArtifactEmbeddedHtml {
		a.Body = ""
	}
	a.HiddenFromAgents, a.ViewerCan.Publish, a.ViewerCan.Delete = false, false, false
	p := map[string]any{"issue": map[string]any{"id": on.i.ID, "number": on.i.Number, "title": on.i.Title}, "artifact": a}
	if version > 0 {
		p["version"] = version
	}
	typ, perm := "issue.evidence."+action, issuePerm(on.i.Confidential)
	if on.pull() {
		typ, perm = "pull.evidence."+action, "repo.pulls.read"
	}
	emit(ctx, typ, perm, p)
}

func evidenceAudited(ctx context.Context, on evidenceOn, e db.Evidence, detail map[string]any) {
	detail["evidence"], detail["evidence_number"], detail["type"] = e.Name, e.Number, e.Type
	if on.i.Confidential {
		delete(detail, "evidence") // its name is the issue's, as the title is
	}
	if on.pull() {
		pullAudited(ctx, on.i, detail)
		return
	}
	issueAudited(ctx, on.i, detail)
}

func provenanceDetail(detail map[string]any, v db.InsertEvidenceVersionRow) {
	if v.RunNumber != nil {
		detail["run"] = *v.RunNumber
	}
	if v.JobName != nil {
		detail["job"] = *v.JobName
	}
	if v.AgentTaskNumber != nil {
		detail["agent_task"] = *v.AgentTaskNumber
	}
}

// --- the operations, shared ---

func (s *Server) listEvidence(ctx context.Context, number int64, pullPath bool, typ, commit, cursor string, limit api.LimitParam) (api.IssueArtifactPage, error) {
	on, err := s.evidenceIssue(ctx, number, pullPath)
	if err != nil {
		return api.IssueArtifactPage{}, err
	}
	off, err := pageOf32(cursor)
	if err != nil {
		return api.IssueArtifactPage{}, err
	}
	lim := limitOr(limit)
	arg := db.ListEvidenceParams{IssueID: on.i.ID, Type: typ, Off: off, Lim: int32(lim + 1)} // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	switch {
	case commit == "all":
	case commit == "current" || (commit == "" && on.pull()):
		if on.head != "" {
			arg.Commit, arg.Uncommitted = on.head, true
		}
	case commit == "":
	default:
		c := strings.ToLower(commit)
		if !commitSHA.MatchString(c) {
			return api.IssueArtifactPage{}, invalid("commit_oid", "current, all or a commit's full SHA.")
		}
		arg.Commit = c
	}
	rows, err := q(ctx).ListEvidence(ctx, arg)
	if err != nil {
		return api.IssueArtifactPage{}, internalError(err)
	}
	page := api.IssueArtifactPage{}
	if len(rows) > lim {
		rows, page.NextCursor = rows[:lim], encodeCursor(strconv.Itoa(int(off)+lim))
	}
	ls := make([]evidenceLatest, len(rows))
	for k, r := range rows {
		ls[k] = evidenceLatest{r.Evidence, r.VersionID, r.CommitSha, r.Url, r.WriterID, r.Body}
	}
	page.Items, err = s.evidenceAPI(ctx, on, ls)
	return page, err
}

// create adds new evidence and its first version.
func (s *Server) createEvidence(ctx context.Context, on evidenceOn, typ api.IssueArtifactType, name, desc string, body, link *string,
	commit string, sign bool) (api.IssueArtifact, error) {
	if typ == "" {
		typ = api.ArtifactGeneric
	}
	if !typ.Valid() {
		return api.IssueArtifact{}, invalid("type", "generic, plan, link or embedded_html.")
	}
	if err := checkEvidenceName(name); err != nil {
		return api.IssueArtifact{}, err
	}
	if err := checkDescription(desc); err != nil {
		return api.IssueArtifact{}, err
	}
	c, err := checkContent(string(typ), body, link)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	sha, err := s.commitFor(ctx, on, commit)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	if err := q(ctx).LockEvidence(ctx, on.i.ID); err != nil {
		return api.IssueArtifact{}, internalError(err)
	}
	counts, err := q(ctx).EvidenceCounts(ctx, on.i.ID)
	if err != nil {
		return api.IssueArtifact{}, internalError(err)
	}
	if counts.Live >= maxEvidencePerIssue {
		return api.IssueArtifact{}, problem(http.StatusUnprocessableEntity, "too_many", "An issue has at most 100 pieces of evidence.")
	}
	if _, err := on.find(ctx, name); err == nil {
		return api.IssueArtifact{}, problem(http.StatusConflict, "name_taken", "There is evidence named "+strconv.Quote(name)+" here already.")
	}
	actor, behalf := on.sc.actor()
	e, err := q(ctx).CreateEvidence(ctx, db.CreateEvidenceParams{RepoID: on.sc.rid, IssueID: on.i.ID, Number: counts.Top + 1, Name: name,
		Type: string(typ), Description: desc, CreatorID: actor, OnBehalfOf: behalf, At: s.now()})
	if err != nil {
		return api.IssueArtifact{}, internalError(err)
	}
	v, err := s.writeVersion(ctx, on, e, 1, c, sha, nil, sign)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	if err := s.timeline(ctx, on.sc, on.i.ID, "evidence_created", map[string]any{"number": e.Number, "name": e.Name, "type": e.Type}); err != nil {
		return api.IssueArtifact{}, internalError(err)
	}
	out, err := s.rereadEvidence(ctx, on, e.Number)
	if err != nil {
		return out, err
	}
	detail := map[string]any{"version": 1, "created": true}
	provenanceDetail(detail, v)
	evidenceAudited(ctx, on, e, detail)
	evidenceEvent(ctx, on, "created", out, 1)
	return out, nil
}

// publish adds a version to e; c and commit are checked.
func (s *Server) publishEvidence(ctx context.Context, on evidenceOn, e db.Evidence, c evidenceContent, sha *string, restored *int32,
	sign bool) (api.IssueArtifact, error) {
	if !on.mayPublish(e) {
		return api.IssueArtifact{}, needTriage("Adding a version to someone else's evidence")
	}
	n := e.LatestVersion + 1
	v, err := s.writeVersion(ctx, on, e, n, c, sha, restored, sign)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	out, err := s.rereadEvidence(ctx, on, e.Number)
	if err != nil {
		return out, err
	}
	detail := map[string]any{"version": n}
	if restored != nil {
		detail["restored_from"] = *restored
	}
	provenanceDetail(detail, v)
	evidenceAudited(ctx, on, e, detail)
	evidenceEvent(ctx, on, "versioned", out, int(n))
	return out, nil
}

func ifMatchVersion(h string, version int32) bool {
	for _, t := range strings.Split(h, ",") {
		t = strings.TrimPrefix(strings.TrimSpace(t), "W/")
		if t == "*" || strings.Trim(t, `"`) == strconv.Itoa(int(version)) {
			return true
		}
	}
	return false
}

// put creates evidence by name, or adds a version to it.
func (s *Server) putEvidence(ctx context.Context, number int64, pullPath bool, name, ifMatch string, b api.PutIssueArtifact) (api.IssueArtifact, bool, error) {
	on, err := s.evidenceIssue(ctx, number, pullPath)
	if err != nil {
		return api.IssueArtifact{}, false, err
	}
	if err := on.writable(); err != nil {
		return api.IssueArtifact{}, false, err
	}
	if allDigits.MatchString(name) {
		return api.IssueArtifact{}, false, problem(http.StatusUnprocessableEntity, "name_required", "PUT takes the evidence's name, not its number.")
	}
	if err := q(ctx).LockEvidence(ctx, on.i.ID); err != nil {
		return api.IssueArtifact{}, false, internalError(err)
	}
	r, err := on.find(ctx, name)
	var p *Problem
	switch {
	case err == nil:
	case errors.As(err, &p) && p.Status == http.StatusNotFound:
		if ifMatch != "" && strings.TrimSpace(ifMatch) != "*" {
			return api.IssueArtifact{}, false, problem(http.StatusPreconditionFailed, "precondition_failed", "There is no evidence of that name yet.")
		}
		out, err := s.createEvidence(ctx, on, b.Type, name, b.Description, ptrIf(b.Body), ptrIf(b.Url), b.CommitOid, b.Sign)
		return out, true, err
	default:
		return api.IssueArtifact{}, false, err
	}
	e := r.Evidence
	if b.Type != "" && string(b.Type) != e.Type {
		return api.IssueArtifact{}, false, problem(http.StatusConflict, "type_fixed", "The evidence is "+e.Type+": its type can't change.")
	}
	if ifMatch != "" && !ifMatchVersion(ifMatch, e.LatestVersion) {
		return api.IssueArtifact{}, false, problem(http.StatusPreconditionFailed, "precondition_failed",
			"The evidence has a newer version ("+strconv.Itoa(int(e.LatestVersion))+") than If-Match names.")
	}
	if !on.mayPublish(e) {
		return api.IssueArtifact{}, false, needTriage("Adding a version to someone else's evidence")
	}
	if err := checkDescription(b.Description); err != nil {
		return api.IssueArtifact{}, false, err
	}
	c, err := checkContent(e.Type, ptrIf(b.Body), ptrIf(b.Url))
	if err != nil {
		return api.IssueArtifact{}, false, err
	}
	sha, err := s.commitFor(ctx, on, b.CommitOid)
	if err != nil {
		return api.IssueArtifact{}, false, err
	}
	if b.Description != "" && b.Description != e.Description {
		if err := q(ctx).SetEvidenceDescription(ctx, db.SetEvidenceDescriptionParams{ID: e.ID, Description: b.Description, At: s.now()}); err != nil {
			return api.IssueArtifact{}, false, internalError(err)
		}
	}
	out, err := s.publishEvidence(ctx, on, e, c, sha, nil, b.Sign)
	return out, false, err
}

func ptrIf(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// update adds a version from what the request changes, or changes the
// description alone.
func (s *Server) updateEvidence(ctx context.Context, number int64, pullPath bool, ref string, b api.UpdateIssueArtifact) (api.IssueArtifact, error) {
	on, err := s.evidenceIssue(ctx, number, pullPath)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	if err := on.writable(); err != nil {
		return api.IssueArtifact{}, err
	}
	r, err := on.find(ctx, ref)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	e := r.Evidence
	if !on.mayPublish(e) {
		return api.IssueArtifact{}, needTriage("Changing someone else's evidence")
	}
	if b.Description != nil {
		if err := checkDescription(*b.Description); err != nil {
			return api.IssueArtifact{}, err
		}
	}
	versioned := b.Body != nil || b.Url != nil || b.CommitOid != nil
	var c evidenceContent
	var sha *string
	if versioned {
		body, link := b.Body, b.Url
		if body == nil && link == nil { // only the commit: the same content
			if e.Type == string(api.ArtifactLink) {
				link = r.Url
			} else {
				body = &r.Body
			}
		}
		if c, err = checkContent(e.Type, body, link); err != nil {
			return api.IssueArtifact{}, err
		}
		switch {
		case b.CommitOid != nil:
			if sha, err = s.commitFor(ctx, on, *b.CommitOid); err != nil {
				return api.IssueArtifact{}, err
			}
		default:
			sha = r.CommitSha
		}
	}
	if b.Description != nil && *b.Description != e.Description {
		if err := q(ctx).SetEvidenceDescription(ctx, db.SetEvidenceDescriptionParams{ID: e.ID, Description: *b.Description, At: s.now()}); err != nil {
			return api.IssueArtifact{}, internalError(err)
		}
	}
	if versioned {
		return s.publishEvidence(ctx, on, e, c, sha, nil, b.Sign != nil && *b.Sign)
	}
	out, err := s.rereadEvidence(ctx, on, e.Number)
	if err != nil {
		return out, err
	}
	evidenceAudited(ctx, on, e, map[string]any{"description": true})
	evidenceEvent(ctx, on, "versioned", out, 0)
	return out, nil
}

func (s *Server) deleteEvidence(ctx context.Context, number int64, pullPath bool, ref string) error {
	on, err := s.evidenceIssue(ctx, number, pullPath)
	if err != nil {
		return err
	}
	if err := on.sc.writable(); err != nil {
		return err
	}
	r, err := on.find(ctx, ref)
	if err != nil {
		return err
	}
	e := r.Evidence
	if !on.mayPublish(e) {
		return needTriage("Deleting someone else's evidence")
	}
	n, err := q(ctx).EvidenceVersionCount(ctx, e.ID)
	if err != nil {
		return internalError(err)
	}
	out, err := s.oneEvidence(ctx, on, r)
	if err != nil {
		return err
	}
	actor, _ := on.sc.actor()
	if err := q(ctx).DeleteEvidence(ctx, db.DeleteEvidenceParams{ID: e.ID, At: s.now(), By: actor}); err != nil {
		return internalError(err)
	}
	if err := s.timeline(ctx, on.sc, on.i.ID, "evidence_deleted", map[string]any{"number": e.Number, "name": e.Name, "type": e.Type,
		"versions": n}); err != nil {
		return internalError(err)
	}
	evidenceAudited(ctx, on, e, map[string]any{"versions": n})
	evidenceEvent(ctx, on, "deleted", out, 0)
	return nil
}

func (s *Server) getEvidence(ctx context.Context, number int64, pullPath bool, ref, cursor string, limit api.LimitParam) (api.IssueArtifactDetail, error) {
	on, err := s.evidenceIssue(ctx, number, pullPath)
	if err != nil {
		return api.IssueArtifactDetail{}, err
	}
	r, err := on.find(ctx, ref)
	if err != nil {
		return api.IssueArtifactDetail{}, err
	}
	off, err := pageOf32(cursor)
	if err != nil {
		return api.IssueArtifactDetail{}, err
	}
	lim := limitOr(limit)
	vs, err := q(ctx).EvidenceVersions(ctx, db.EvidenceVersionsParams{ArtifactID: r.Evidence.ID, Off: off, Lim: int32(lim + 1)}) // #nosec G115 -- lim is at most 100, the limit parameter's maximum
	if err != nil {
		return api.IssueArtifactDetail{}, internalError(err)
	}
	total, err := q(ctx).EvidenceVersionCount(ctx, r.Evidence.ID)
	if err != nil {
		return api.IssueArtifactDetail{}, internalError(err)
	}
	out := api.IssueArtifactDetail{TotalCount: int(total)}
	if len(vs) > lim {
		vs, out.HasNextPage, out.NextCursor = vs[:lim], true, encodeCursor(strconv.Itoa(int(off)+lim))
	}
	if out.Artifact, err = s.oneEvidence(ctx, on, r); err != nil {
		return out, err
	}
	rows := make([]db.GetEvidenceVersionRow, len(vs))
	for k, v := range vs {
		rows[k] = db.GetEvidenceVersionRow{ID: v.ID, Version: v.Version, Url: v.Url, CommitSha: v.CommitSha, RestoredFrom: v.RestoredFrom,
			WriterID: v.WriterID, OnBehalfOf: v.OnBehalfOf, RunNumber: v.RunNumber, JobName: v.JobName, AgentTaskNumber: v.AgentTaskNumber,
			ByAgent: v.ByAgent, Signed: v.Signed, SignError: v.SignError, CreatedAt: v.CreatedAt, Size: v.Size, Sha256: v.Sha256,
			Signature: v.Signature, SignTries: v.SignTries, SignedAt: v.SignedAt, SignPending: v.SignPending}
	}
	out.Versions, err = s.versionsAPI(ctx, on, r.Evidence, rows, false)
	return out, err
}

func (s *Server) versionsAPI(ctx context.Context, on evidenceOn, e db.Evidence, vs []db.GetEvidenceVersionRow, bodies bool) ([]api.IssueArtifactVersion, error) {
	out := make([]api.IssueArtifactVersion, 0, len(vs))
	who, ids := idSet{}, make([]uuid.UUID, len(vs))
	for k, v := range vs {
		who.add(v.WriterID, v.OnBehalfOf)
		ids[k] = v.ID
	}
	by, err := refs(ctx, who.list())
	if err != nil {
		return nil, internalError(err)
	}
	hidden, err := s.evidenceHidden(ctx, ids)
	if err != nil {
		return nil, err
	}
	keys, err := evidenceKeys(ctx, vs)
	if err != nil {
		return nil, err
	}
	for _, v := range vs {
		a := api.IssueArtifactVersion{Version: int(v.Version), Name: e.Name, Type: api.IssueArtifactType(e.Type), Size: v.Size, Sha256: v.Sha256, Actor: refOf(by, v.WriterID),
			CreatedAt: v.CreatedAt, HiddenFromAgents: hidden[v.ID], Provenance: api.IssueArtifactProvenance{Agent: v.ByAgent}}
		if v.OnBehalfOf != nil {
			a.OnBehalfOf = refOf(by, v.OnBehalfOf)
		}
		if v.Url != nil {
			a.Url = *v.Url
		}
		if v.CommitSha != nil {
			a.CommitOid = *v.CommitSha
			a.Outdated = on.head != "" && *v.CommitSha != on.head
		}
		if v.RestoredFrom != nil {
			a.RestoredFrom = int(*v.RestoredFrom)
		}
		if v.RunNumber != nil {
			a.Provenance.Run = *v.RunNumber
		}
		if v.JobName != nil {
			a.Provenance.Job = *v.JobName
		}
		if v.AgentTaskNumber != nil {
			a.Provenance.AgentTask = *v.AgentTaskNumber
		}
		a.Signature = evidenceSignature(on, e, v, keys)
		if bodies && !a.HiddenFromAgents {
			a.Body = v.Body
		}
		out = append(out, a)
	}
	return out, nil
}

// version is one version of ref, with its body, unless it is hidden from
// the caller, an agent.
func (s *Server) evidenceVersion(ctx context.Context, number int64, pullPath bool, ref string, version int) (evidenceOn, db.Evidence, db.GetEvidenceVersionRow, error) {
	on, err := s.evidenceIssue(ctx, number, pullPath)
	if err != nil {
		return on, db.Evidence{}, db.GetEvidenceVersionRow{}, err
	}
	r, err := on.find(ctx, ref)
	if err != nil {
		return on, db.Evidence{}, db.GetEvidenceVersionRow{}, err
	}
	none := problem(http.StatusNotFound, "not_found", "The evidence has no version "+strconv.Itoa(version)+": it was never written, or is past the audit window.")
	if version < 1 || version > math.MaxInt32 {
		return on, r.Evidence, db.GetEvidenceVersionRow{}, none
	}
	v, err := q(ctx).GetEvidenceVersion(ctx, db.GetEvidenceVersionParams{ArtifactID: r.Evidence.ID, Version: int32(version)})
	if store.NotFound(err) {
		return on, r.Evidence, v, none
	}
	if err != nil {
		return on, r.Evidence, v, internalError(err)
	}
	hidden, err := s.evidenceHidden(ctx, []uuid.UUID{v.ID})
	if err != nil {
		return on, r.Evidence, v, err
	}
	if hidden[v.ID] {
		return on, r.Evidence, v, hiddenEvidence()
	}
	return on, r.Evidence, v, nil
}

func (s *Server) getEvidenceVersion(ctx context.Context, number int64, pullPath bool, ref string, version int) (api.IssueArtifactVersion, error) {
	on, e, v, err := s.evidenceVersion(ctx, number, pullPath, ref, version)
	if err != nil {
		return api.IssueArtifactVersion{}, err
	}
	out, err := s.versionsAPI(ctx, on, e, []db.GetEvidenceVersionRow{v}, true)
	if err != nil {
		return api.IssueArtifactVersion{}, err
	}
	return out[0], nil
}

func (s *Server) restoreEvidence(ctx context.Context, number int64, pullPath bool, ref string, version int) (api.IssueArtifact, error) {
	on, e, v, err := s.evidenceVersion(ctx, number, pullPath, ref, version)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	if err := on.writable(); err != nil {
		return api.IssueArtifact{}, err
	}
	if err := q(ctx).LockEvidence(ctx, on.i.ID); err != nil {
		return api.IssueArtifact{}, internalError(err)
	}
	c := evidenceContent{url: v.Url}
	if v.Url == nil {
		body := v.Body
		c = evidenceContent{body: &body}
	}
	from := v.Version
	// Restoring a signed version (or one to be) signs the new one.
	return s.publishEvidence(ctx, on, e, c, v.CommitSha, &from, v.Signed || v.SignPending)
}

// evidenceBody serves a version's body as it was written: Markdown as
// text, HTML inert (decision 10).
type evidenceBody struct {
	body, mime string
}

func (s *Server) evidenceContentOf(ctx context.Context, number int64, pullPath bool, ref string, version int) (evidenceBody, error) {
	_, e, v, err := s.evidenceVersion(ctx, number, pullPath, ref, version)
	if err != nil {
		return evidenceBody{}, err
	}
	if v.Url != nil {
		return evidenceBody{}, problem(http.StatusNotFound, "not_found", "A link has no body: its url is the version's.")
	}
	mime := evidenceMarkdownMIME
	if e.Type == string(api.ArtifactEmbeddedHtml) {
		mime = evidenceHTMLMIME
	}
	return evidenceBody{body: v.Body, mime: mime}, nil
}

func (b evidenceBody) visit(w http.ResponseWriter) error {
	h := w.Header()
	h.Set("Content-Type", b.mime)
	h.Set("Content-Length", strconv.Itoa(len(b.body)))
	h.Set("Content-Security-Policy", evidenceHTMLPolicy)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "private, no-cache") // asked again each time: access can end
	w.WriteHeader(http.StatusOK)
	_, err := io.WriteString(w, b.body)
	return err
}

func (b evidenceBody) VisitGetIssueArtifactContentResponse(w http.ResponseWriter) error {
	return b.visit(w)
}
func (b evidenceBody) VisitGetPullArtifactContentResponse(w http.ResponseWriter) error {
	return b.visit(w)
}

// --- the issues path ---

func (s *Server) ListIssueArtifacts(ctx context.Context, req api.ListIssueArtifactsRequestObject) (api.ListIssueArtifactsResponseObject, error) {
	p := req.Params
	out, err := s.listEvidence(ctx, req.Number, false, string(p.Type), p.CommitOid, p.Cursor, p.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListIssueArtifacts200JSONResponse(out), nil
}

func (s *Server) CreateIssueArtifact(ctx context.Context, req api.CreateIssueArtifactRequestObject) (api.CreateIssueArtifactResponseObject, error) {
	out, err := s.createFromRequest(ctx, req.Number, false, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreateIssueArtifact201JSONResponse(out), nil
}

func (s *Server) createFromRequest(ctx context.Context, number int64, pullPath bool, b api.CreateIssueArtifact) (api.IssueArtifact, error) {
	on, err := s.evidenceIssue(ctx, number, pullPath)
	if err != nil {
		return api.IssueArtifact{}, err
	}
	if err := on.writable(); err != nil {
		return api.IssueArtifact{}, err
	}
	return s.createEvidence(ctx, on, b.Type, b.Name, b.Description, ptrIf(b.Body), ptrIf(b.Url), b.CommitOid, b.Sign)
}

func (s *Server) GetIssueArtifact(ctx context.Context, req api.GetIssueArtifactRequestObject) (api.GetIssueArtifactResponseObject, error) {
	out, err := s.getEvidence(ctx, req.Number, false, req.Artifact, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.GetIssueArtifact200JSONResponse(out), nil
}

func (s *Server) PutIssueArtifact(ctx context.Context, req api.PutIssueArtifactRequestObject) (api.PutIssueArtifactResponseObject, error) {
	out, created, err := s.putEvidence(ctx, req.Number, false, req.Artifact, req.Params.IfMatch, *req.Body)
	if err != nil {
		return nil, err
	}
	if created {
		return api.PutIssueArtifact201JSONResponse(out), nil
	}
	return api.PutIssueArtifact200JSONResponse(out), nil
}

func (s *Server) UpdateIssueArtifact(ctx context.Context, req api.UpdateIssueArtifactRequestObject) (api.UpdateIssueArtifactResponseObject, error) {
	out, err := s.updateEvidence(ctx, req.Number, false, req.Artifact, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdateIssueArtifact200JSONResponse(out), nil
}

func (s *Server) DeleteIssueArtifact(ctx context.Context, req api.DeleteIssueArtifactRequestObject) (api.DeleteIssueArtifactResponseObject, error) {
	if err := s.deleteEvidence(ctx, req.Number, false, req.Artifact); err != nil {
		return nil, err
	}
	return api.DeleteIssueArtifact204Response{}, nil
}

func (s *Server) GetIssueArtifactVersion(ctx context.Context, req api.GetIssueArtifactVersionRequestObject) (api.GetIssueArtifactVersionResponseObject, error) {
	out, err := s.getEvidenceVersion(ctx, req.Number, false, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return api.GetIssueArtifactVersion200JSONResponse(out), nil
}

func (s *Server) GetIssueArtifactContent(ctx context.Context, req api.GetIssueArtifactContentRequestObject) (api.GetIssueArtifactContentResponseObject, error) {
	out, err := s.evidenceContentOf(ctx, req.Number, false, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) RestoreIssueArtifactVersion(ctx context.Context, req api.RestoreIssueArtifactVersionRequestObject) (api.RestoreIssueArtifactVersionResponseObject, error) {
	out, err := s.restoreEvidence(ctx, req.Number, false, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return api.RestoreIssueArtifactVersion201JSONResponse(out), nil
}

// --- the pulls path ---

func (s *Server) ListPullArtifacts(ctx context.Context, req api.ListPullArtifactsRequestObject) (api.ListPullArtifactsResponseObject, error) {
	p := req.Params
	out, err := s.listEvidence(ctx, req.Number, true, string(p.Type), p.CommitOid, p.Cursor, p.Limit)
	if err != nil {
		return nil, err
	}
	return api.ListPullArtifacts200JSONResponse(out), nil
}

func (s *Server) CreatePullArtifact(ctx context.Context, req api.CreatePullArtifactRequestObject) (api.CreatePullArtifactResponseObject, error) {
	out, err := s.createFromRequest(ctx, req.Number, true, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.CreatePullArtifact201JSONResponse(out), nil
}

func (s *Server) GetPullArtifact(ctx context.Context, req api.GetPullArtifactRequestObject) (api.GetPullArtifactResponseObject, error) {
	out, err := s.getEvidence(ctx, req.Number, true, req.Artifact, req.Params.Cursor, req.Params.Limit)
	if err != nil {
		return nil, err
	}
	return api.GetPullArtifact200JSONResponse(out), nil
}

func (s *Server) PutPullArtifact(ctx context.Context, req api.PutPullArtifactRequestObject) (api.PutPullArtifactResponseObject, error) {
	out, created, err := s.putEvidence(ctx, req.Number, true, req.Artifact, req.Params.IfMatch, *req.Body)
	if err != nil {
		return nil, err
	}
	if created {
		return api.PutPullArtifact201JSONResponse(out), nil
	}
	return api.PutPullArtifact200JSONResponse(out), nil
}

func (s *Server) UpdatePullArtifact(ctx context.Context, req api.UpdatePullArtifactRequestObject) (api.UpdatePullArtifactResponseObject, error) {
	out, err := s.updateEvidence(ctx, req.Number, true, req.Artifact, *req.Body)
	if err != nil {
		return nil, err
	}
	return api.UpdatePullArtifact200JSONResponse(out), nil
}

func (s *Server) DeletePullArtifact(ctx context.Context, req api.DeletePullArtifactRequestObject) (api.DeletePullArtifactResponseObject, error) {
	if err := s.deleteEvidence(ctx, req.Number, true, req.Artifact); err != nil {
		return nil, err
	}
	return api.DeletePullArtifact204Response{}, nil
}

func (s *Server) GetPullArtifactVersion(ctx context.Context, req api.GetPullArtifactVersionRequestObject) (api.GetPullArtifactVersionResponseObject, error) {
	out, err := s.getEvidenceVersion(ctx, req.Number, true, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return api.GetPullArtifactVersion200JSONResponse(out), nil
}

func (s *Server) GetPullArtifactContent(ctx context.Context, req api.GetPullArtifactContentRequestObject) (api.GetPullArtifactContentResponseObject, error) {
	out, err := s.evidenceContentOf(ctx, req.Number, true, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Server) RestorePullArtifactVersion(ctx context.Context, req api.RestorePullArtifactVersionRequestObject) (api.RestorePullArtifactVersionResponseObject, error) {
	out, err := s.restoreEvidence(ctx, req.Number, true, req.Artifact, req.Version)
	if err != nil {
		return nil, err
	}
	return api.RestorePullArtifactVersion201JSONResponse(out), nil
}

// --- retention ---

func retentionOut(r db.OrgEvidenceRetentionRow) api.OrgEvidenceRetention {
	return api.OrgEvidenceRetention{Days: intp(r.OrgDays), EnterpriseDays: intp(r.EnterpriseDays), AuditDays: intp(r.AuditDays), WindowDays: int(r.WindowDays)}
}

func (s *Server) GetOrganizationEvidenceRetention(ctx context.Context, req api.GetOrganizationEvidenceRetentionRequestObject) (api.GetOrganizationEvidenceRetentionResponseObject, error) {
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	r, err := q(ctx).OrgEvidenceRetention(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetOrganizationEvidenceRetention200JSONResponse(retentionOut(r)), nil
}

func daysOrNil(d int32) *int {
	if d == 0 {
		return nil
	}
	v := int(d)
	return &v
}

func evidenceDays(d *int) error {
	if d != nil && (*d < 1 || *d > 36500) {
		return invalid("days", "Keep for 1 to 36500 days, or null for the audit window.")
	}
	return nil
}

func (s *Server) UpdateOrganizationEvidenceRetention(ctx context.Context, req api.UpdateOrganizationEvidenceRetentionRequestObject) (api.UpdateOrganizationEvidenceRetentionResponseObject, error) {
	d := req.Body.Days
	if err := evidenceDays(d); err != nil {
		return nil, err
	}
	a, err := q(ctx).AuthorizeOrg(ctx, req.Org)
	if err != nil {
		return nil, internalError(err)
	}
	was, err := q(ctx).SetOrgEvidenceRetention(ctx, db.SetOrgEvidenceRetentionParams{Org: a.OrgID, Days: int32p(d)})
	if err != nil {
		if store.IsCode(err, "42501") {
			return nil, problem(http.StatusForbidden, "forbidden", "Only those with org.security.write set the org's evidence retention.")
		}
		return nil, internalError(err)
	}
	r, err := q(ctx).OrgEvidenceRetention(ctx, a.OrgID)
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "org:" + req.Org
	st.detail = map[string]any{"org": req.Org, "days": d, "was": daysOrNil(was), "window_days": r.WindowDays}
	return api.UpdateOrganizationEvidenceRetention200JSONResponse(retentionOut(r)), nil
}

func enterpriseRetentionOut(days, audit *int32) api.EnterpriseEvidenceRetention {
	w := 395
	if audit != nil {
		w = int(*audit)
	}
	if days != nil && int(*days) > w {
		w = int(*days)
	}
	return api.EnterpriseEvidenceRetention{Days: intp(days), AuditDays: intp(audit), WindowDays: w}
}

func (s *Server) GetEnterpriseEvidenceRetention(ctx context.Context, req api.GetEnterpriseEvidenceRetentionRequestObject) (api.GetEnterpriseEvidenceRetentionResponseObject, error) {
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).EnterpriseEvidenceRetention(ctx, eid)
	if store.NotFound(err) {
		return nil, notFound()
	}
	if err != nil {
		return nil, internalError(err)
	}
	return api.GetEnterpriseEvidenceRetention200JSONResponse(enterpriseRetentionOut(r.Days, r.AuditDays)), nil
}

func (s *Server) UpdateEnterpriseEvidenceRetention(ctx context.Context, req api.UpdateEnterpriseEvidenceRetentionRequestObject) (api.UpdateEnterpriseEvidenceRetentionResponseObject, error) {
	d := req.Body.Days
	if err := evidenceDays(d); err != nil {
		return nil, err
	}
	eid, err := enterpriseID(ctx, req.Enterprise)
	if err != nil {
		return nil, err
	}
	r, err := q(ctx).SetEnterpriseEvidenceRetention(ctx, db.SetEnterpriseEvidenceRetentionParams{EnterpriseID: eid, Days: int32p(d)})
	if err != nil {
		return nil, internalError(err)
	}
	if !r.Ok {
		return nil, problem(http.StatusForbidden, "forbidden", "Only the enterprise's owners set its evidence retention.")
	}
	now, err := q(ctx).EnterpriseEvidenceRetention(ctx, eid)
	if err != nil {
		return nil, internalError(err)
	}
	st := stateFrom(ctx)
	st.resource = "enterprise:" + eid.String()
	st.detail = map[string]any{"days": d, "was": intp(r.Was)}
	return api.UpdateEnterpriseEvidenceRetention200JSONResponse(enterpriseRetentionOut(now.Days, now.AuditDays)), nil
}

// --- pruning ---

// PruneEvidence drops the versions past their repo's audit window, and
// deleted evidence once the window has passed since its delete, unless a
// legal hold keeps them, each repo's drop audited by count; it says how
// many versions went. For tests and RunEvidencePruning.
func (s *Server) PruneEvidence(ctx context.Context) (int64, error) {
	var total int64
	for {
		n, err := s.store.Queries().PruneEvidence(ctx, db.PruneEvidenceParams{At: s.now(), Lim: evidencePruneBatch})
		total += n
		if err != nil || n < evidencePruneBatch {
			return total, err
		}
	}
}

// RunEvidencePruning prunes evidence every interval (a day), on one
// replica at a time, until ctx ends.
func (s *Server) RunEvidencePruning(ctx context.Context, every time.Duration) {
	for {
		var n int64
		err := metrics.Run(ctx, "evidence_pruning", func(ctx context.Context) error {
			_, err := s.leader(ctx, "evidence-pruning", func(ctx context.Context) (err error) {
				n, err = s.PruneEvidence(ctx)
				return err
			})
			return err
		})
		if err != nil && ctx.Err() == nil {
			slog.Warn("evidence: pruning", "err", err)
		} else if n > 0 {
			slog.Info("evidence: pruned", "versions", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(every):
		}
	}
}
