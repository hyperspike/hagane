package client

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"path"
	"slices"
	"strings"

	"connectrpc.com/connect/v2"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	codeboardv1 "github.com/hyperspike/hagane/internal/codeboard/rpc/gen/codeboard/v1"
)

// Decision record imports (docs/decisions/decision-record-memories.md):
// after a sync of the default branch ingests a commit, the client reads the
// repository's decision records from that commit's tree and creates,
// updates or retires the memory imported from each, through the server's
// ImportDocuments, as the syncing principal. The scope opts in (a
// maintainer, source mode full); the repository chooses the files.

// DefaultDecisionPatterns are the records imported when .codeboard/config
// does not say.
var DefaultDecisionPatterns = []string{"docs/decisions/*.md", "docs/adr/**/*.md"}

const (
	// maxDecisionBytes skips larger files: a record that size is not one.
	maxDecisionBytes = 1 << 20
	// maxDecisionsPerCall is the server's limit (memory.MaxImportDocuments).
	maxDecisionsPerCall = 200
	// maxDecisionFiles bounds one sync's imports.
	maxDecisionFiles = 5000
)

// DecisionOutcome counts one sync's imports.
type DecisionOutcome struct {
	Created    int `json:"created,omitempty"`
	Updated    int `json:"updated,omitempty"`
	Renamed    int `json:"renamed,omitempty"`
	Removed    int `json:"removed,omitempty"`
	Superseded int `json:"superseded,omitempty"`
	// Pending counts supersessions left for a maintainer.
	Pending int `json:"supersede_pending,omitempty"`
	Failed  int `json:"failed,omitempty"`
}

func (o DecisionOutcome) empty() bool { return o == DecisionOutcome{} }

// decisionsOff is the developer's veto: CODEBOARD_CLIENT_DECISIONS=off.
func decisionsOff(getenv Getenv) bool {
	return getenv != nil && strings.EqualFold(strings.TrimSpace(getenv("CODEBOARD_CLIENT_DECISIONS")), "off")
}

// DecisionPatternsFor is which files of the repository at root are
// decision records: "decisions = PATTERN, ..." in .codeboard/config
// (brackets and quotes allowed, as in decisions = ["docs/adr/*.md"]),
// "decisions = off" for none, DefaultDecisionPatterns when it says nothing.
// Patterns are slash-separated; * matches within a path segment and **
// any number of segments.
func DecisionPatternsFor(root string) []string {
	v, ok := repoConfigValue(root, "decisions")
	if !ok {
		return DefaultDecisionPatterns
	}
	return parseDecisionPatterns(v)
}

func parseDecisionPatterns(v string) []string {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "off", "false", "no", "none", "[]":
		return nil
	case "on", "true", "yes", "default":
		return DefaultDecisionPatterns
	}
	v = strings.Trim(strings.TrimSpace(v), "[]")
	var out []string
	for _, p := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		p = strings.Trim(p, `"'`)
		if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, `\`) {
			continue
		}
		if _, err := path.Match(strings.ReplaceAll(p, "**", "*"), ""); err != nil {
			continue
		}
		out = append(out, path.Clean(p))
	}
	return out
}

// matchGlob matches a slash-separated path against pattern, in which **
// stands for any number of whole segments.
func matchGlob(pattern, name string) bool {
	return matchSegments(strings.Split(pattern, "/"), strings.Split(name, "/"))
}

func matchSegments(ps, ns []string) bool {
	for len(ps) > 0 {
		if ps[0] == "**" {
			for i := 0; i <= len(ns); i++ {
				if matchSegments(ps[1:], ns[i:]) {
					return true
				}
			}
			return false
		}
		if len(ns) == 0 {
			return false
		}
		if ok, _ := path.Match(ps[0], ns[0]); !ok {
			return false
		}
		ps, ns = ps[1:], ns[1:]
	}
	return len(ns) == 0
}

// decisionBranch is the branch whose records are imported:
// "decisions-branch = NAME" in .codeboard/config, else the repository's
// default branch.
func (s *Syncer) decisionBranch() string {
	if v, ok := repoConfigValue(s.Repo.Root, "decisions-branch"); ok && strings.TrimSpace(v) != "" {
		return strings.TrimSpace(v)
	}
	return s.Repo.DefaultBranch()
}

// DocumentLinks is the server's answer to DocumentLinks.
type DocumentLinks struct {
	Enabled bool
	Reason  string
	Links   []*codeboardv1.DocumentLink
	// PortalPath and HasPortal say where the server's portal is.
	PortalPath string
	HasPortal  bool
}

// DocumentLinks asks whether scope imports decision records, and which
// documents of repo it has imported.
func (a *API) DocumentLinks(ctx context.Context, scope, repo string) (DocumentLinks, error) {
	res, err := a.graphClient().DocumentLinks(ctx, &codeboardv1.DocumentLinksRequest{Scope: scope, Repo: repo})
	if err != nil {
		return DocumentLinks{}, apiError(err)
	}
	return DocumentLinks{Enabled: res.GetEnabled(), Reason: res.GetReason(), Links: res.GetLinks(),
		PortalPath: res.GetPortalPath(), HasPortal: res.GetPortalPath() != "" || res.GetPortalAtRoot()}, nil
}

// ImportDocuments sends one batch of imports.
func (a *API) ImportDocuments(ctx context.Context, req *codeboardv1.ImportDocumentsRequest) ([]*codeboardv1.ImportDocumentResult, error) {
	res, err := a.graphClient().ImportDocuments(ctx, req)
	if err != nil {
		return nil, apiError(err)
	}
	return res.GetResults(), nil
}

// importDecisions imports the decision records of head's tree, when the
// repository, the developer, the branch and the scope all allow it. A
// failure is logged: the graph sync it follows has already succeeded.
func (s *Syncer) importDecisions(ctx context.Context, head Head, fsys fs.FS, force bool) DecisionOutcome {
	return s.runDecisionImport(ctx, head, fsys, force).DecisionOutcome
}

// DecisionReport is one import run, with why it did nothing when it did.
type DecisionReport struct {
	DecisionOutcome
	Commit string `json:"commit,omitempty"`
	Branch string `json:"branch,omitempty"`
	// Sent counts records sent to the server; the rest were unchanged.
	Sent int `json:"sent"`
	// Skipped says why nothing was imported.
	Skipped string `json:"skipped,omitempty"`
}

func (s *Syncer) runDecisionImport(ctx context.Context, head Head, fsys fs.FS, force bool) DecisionReport {
	rep := DecisionReport{Commit: head.Commit}
	out := &rep.DecisionOutcome
	if s.NoDecisions {
		rep.Skipped = "CODEBOARD_CLIENT_DECISIONS=off on this machine"
		return rep
	}
	if fsys == nil {
		rep.Skipped = "no commit to read"
		return rep
	}
	patterns := DecisionPatternsFor(s.Repo.Root)
	if len(patterns) == 0 {
		rep.Skipped = "the repository's .codeboard/config says decisions = off"
		return rep
	}
	rep.Branch = s.decisionBranch()
	if rep.Branch == "" || head.Ref != rep.Branch {
		rep.Skipped = fmt.Sprintf("records are imported from %q only, and %q is checked out", rep.Branch, head.Ref)
		if rep.Branch == "" {
			rep.Skipped = "no default branch found (no origin/HEAD, main or master); set decisions-branch in .codeboard/config"
		}
		return rep
	}
	links, err := s.API.DocumentLinks(ctx, s.Scope, s.RepoName)
	var ae *APIError
	if errors.As(err, &ae) && (ae.Code == connect.CodeUnimplemented || ae.Code == connect.CodePermissionDenied) {
		// An older server, or a reader: nothing to import as.
		rep.Skipped = "the server refused: " + ae.Message
		return rep
	}
	if err != nil {
		s.logger().Warn("decision imports: read links", "err", err)
		rep.Skipped = "reading the imported records failed: " + err.Error()
		return rep
	}
	if !links.Enabled {
		s.logger().Debug("decision imports are off", "reason", links.Reason)
		rep.Skipped = "imports are off: " + links.Reason + ". A maintainer of the scope turns them on in the portal's scope page " +
			"(or the operator with codeboard scope source --doc-imports on)"
		return rep
	}
	docs, gone, err := s.planDecisions(ctx, head, fsys, patterns, links, force)
	if err != nil {
		s.logger().Warn("decision imports: read records", "err", err)
		rep.Skipped = "reading the records failed: " + err.Error()
		return rep
	}
	rep.Sent = len(docs) + len(gone)
	if len(docs) == 0 && len(gone) == 0 {
		return rep
	}
	// Records that supersede others go last, so the record they name has
	// been imported by then, in this call or an earlier one.
	slices.SortStableFunc(docs, func(a, b *codeboardv1.ImportDocument) int {
		switch {
		case a.SupersededBy == "" && b.SupersededBy != "":
			return -1
		case a.SupersededBy != "" && b.SupersededBy == "":
			return 1
		}
		return 0
	})
	for len(docs) > 0 || len(gone) > 0 {
		req := &codeboardv1.ImportDocumentsRequest{Scope: s.Scope, Repo: s.RepoName, Ref: head.Ref, Commit: head.Commit}
		n := min(len(docs), maxDecisionsPerCall)
		req.Documents, docs = docs[:n], docs[n:]
		if m := min(len(gone), maxDecisionsPerCall-n); m > 0 {
			req.Removed, gone = gone[:m], gone[m:]
		}
		res, err := s.API.ImportDocuments(ctx, req)
		if err != nil {
			s.logger().Warn("decision imports", "err", err)
			rep.Skipped = "the import failed part way: " + err.Error()
			return rep
		}
		for _, r := range res {
			switch r.GetAction() {
			case "created":
				out.Created++
			case "updated":
				out.Updated++
			case "renamed":
				out.Renamed++
			case "removed":
				out.Removed++
			case "superseded":
				out.Superseded++
			case "supersede_pending":
				out.Pending++
			case "failed":
				out.Failed++
				s.logger().Warn("decision import refused", "path", r.GetPath(), "reason", r.GetMessage())
			}
		}
	}
	if !out.empty() {
		s.logger().Info("imported decision records", "created", out.Created, "updated", out.Updated, "renamed", out.Renamed,
			"removed", out.Removed, "superseded", out.Superseded, "supersede_pending", out.Pending, "failed", out.Failed)
	}
	return rep
}

// ImportDecisions imports every decision record of the checked-out commit
// now (codeboard_import_decisions), after syncing it so the memories match
// a commit the graph holds. Unchanged records are sent too; the server
// revises a memory only when its imported text differs.
func (s *Syncer) ImportDecisions(ctx context.Context) (DecisionReport, error) {
	out, err := s.Sync(ctx)
	if err != nil {
		return DecisionReport{}, err
	}
	switch out.Action {
	case "ingested", "up_to_date":
	default:
		return DecisionReport{Commit: out.Commit, Skipped: "the sync did not reach the server: " + out.Reason}, nil
	}
	fsys, err := s.Repo.TreeFS(out.Commit)
	if err != nil {
		return DecisionReport{}, err
	}
	return s.runDecisionImport(ctx, Head{Commit: out.Commit, Ref: out.Ref}, fsys, true), nil
}

// planDecisions lists the records to send: new ones, changed ones (all of
// them when force), renamed ones, and the paths of imported ones that are
// gone.
func (s *Syncer) planDecisions(ctx context.Context, head Head, fsys fs.FS, patterns []string, links DocumentLinks, force bool) (
	[]*codeboardv1.ImportDocument, []string, error) {
	ids, _ := fsys.(blobIDs)
	current := map[string]string{} // path -> blob
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && (p == ".git" || p == "memories") {
				// memories/ is the git mirror's layout: never import a
				// memory back as a record (mirror-security.md).
				return fs.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(path.Ext(p), ".md") || !slices.ContainsFunc(patterns, func(pat string) bool { return matchGlob(pat, p) }) {
			return nil
		}
		if s.Source.ignored(p) || len(current) >= maxDecisionFiles {
			return nil
		}
		if info, err := d.Info(); err != nil || info.Size() > maxDecisionBytes {
			return nil
		}
		var blob string
		if ids != nil {
			blob, _ = ids.BlobID(p)
		}
		if blob == "" {
			b, err := fs.ReadFile(fsys, p)
			if err != nil {
				return nil
			}
			blob = plumbing.ComputeHash(plumbing.BlobObject, b).String()
		}
		current[p] = blob
		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	linked := map[string]*codeboardv1.DocumentLink{}
	for _, l := range links.Links {
		linked[l.GetPath()] = l
	}
	// Renames: an imported path that is gone, and a new path with no link.
	var goneLinks []*codeboardv1.DocumentLink
	for _, l := range links.Links {
		if _, ok := current[l.GetPath()]; !ok {
			goneLinks = append(goneLinks, l)
		}
	}
	var fresh []string
	for p := range current {
		if linked[p] == nil {
			fresh = append(fresh, p)
		}
	}
	slices.Sort(fresh)
	renamedFrom := map[string]string{} // new path -> old path
	used := map[string]bool{}
	// The same content at a new path is a rename whatever git says.
	for _, p := range fresh {
		for _, l := range goneLinks {
			if !used[l.GetPath()] && l.GetBlob() == current[p] {
				renamedFrom[p], used[l.GetPath()] = l.GetPath(), true
				break
			}
		}
	}
	// Otherwise ask git, from the commit each gone link was imported at.
	byCommit := map[string]bool{}
	for _, l := range goneLinks {
		if !used[l.GetPath()] {
			byCommit[l.GetCommit()] = true
		}
	}
	for c := range byCommit {
		ren, err := s.Repo.Renames(ctx, c, head.Commit)
		if err != nil {
			s.logger().Debug("decision imports: rename detection", "from", c, "err", err)
			continue
		}
		for to, from := range ren {
			if l := linked[from]; l != nil && !used[from] && l.GetCommit() == c && linked[to] == nil && renamedFrom[to] == "" {
				if _, ok := current[to]; ok {
					renamedFrom[to], used[from] = from, true
				}
			}
		}
	}

	var docs []*codeboardv1.ImportDocument
	paths := make([]string, 0, len(current))
	for p := range current {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, p := range paths {
		l := linked[p]
		if l != nil && l.GetBlob() == current[p] && !force {
			continue
		}
		b, err := fs.ReadFile(fsys, p)
		if err != nil {
			return nil, nil, err
		}
		rec := ParseDecisionRecord(p, string(b))
		docs = append(docs, &codeboardv1.ImportDocument{
			Path: p, Blob: current[p], RenamedFrom: renamedFrom[p],
			Title: rec.Title, Content: rec.Content, Rationale: rec.Rationale,
			SourceUri:    s.decisionURI(links, head.Ref, p),
			ChangeNote:   fmt.Sprintf("imported from %s at %s", p, short(head.Commit)),
			SupersededBy: rec.SupersededBy,
		})
	}
	var gone []string
	for _, l := range goneLinks {
		if !used[l.GetPath()] {
			gone = append(gone, l.GetPath())
		}
	}
	slices.Sort(gone)
	return docs, gone, nil
}

// decisionURI is the portal's page for the record's graph node: always
// https on a deployed server, no forge needed, and it checks the reader's
// access. Without a portal there is none.
func (s *Syncer) decisionURI(links DocumentLinks, ref, p string) string {
	if !links.HasPortal {
		return ""
	}
	base, err := url.Parse(strings.TrimRight(s.API.Base, "/"))
	if err != nil || (base.Scheme != "https" && base.Scheme != "http") || base.Host == "" {
		return ""
	}
	q := url.Values{"scope": {s.Scope}, "repo": {s.RepoName}, "ref": {ref}, "node": {p}}
	return base.String() + strings.TrimRight(links.PortalPath, "/") + "/graph/node?" + q.Encode()
}

// DefaultBranch is the repository's default branch: what origin/HEAD
// points at, else main or master when the branch exists, else "".
func (r *Repo) DefaultBranch() string {
	if ref, err := r.git().Reference(plumbing.NewRemoteHEADReferenceName("origin"), false); err == nil &&
		ref.Type() == plumbing.SymbolicReference {
		if name := ref.Target(); name.IsRemote() {
			return strings.TrimPrefix(name.Short(), "origin/")
		}
	}
	for _, b := range []string{"main", "master"} {
		if _, err := r.git().Reference(plumbing.NewBranchReferenceName(b), false); err == nil {
			return b
		}
	}
	return ""
}

// Renames maps each path renamed between two commits to its old path, by
// go-git's rename detection (as co-change uses).
func (r *Repo) Renames(ctx context.Context, from, to string) (map[string]string, error) {
	a, err := r.git().CommitObject(plumbing.NewHash(from))
	if err != nil {
		return nil, err
	}
	b, err := r.git().CommitObject(plumbing.NewHash(to))
	if err != nil {
		return nil, err
	}
	at, err := a.Tree()
	if err != nil {
		return nil, err
	}
	bt, err := b.Tree()
	if err != nil {
		return nil, err
	}
	diff, err := object.DiffTreeWithOptions(ctx, at, bt, object.DefaultDiffTreeOptions)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, d := range diff {
		if d.From.Name != "" && d.To.Name != "" && d.From.Name != d.To.Name {
			out[d.To.Name] = d.From.Name
		}
	}
	return out, nil
}
