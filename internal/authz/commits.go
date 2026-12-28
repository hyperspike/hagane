package authz

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	hookv1 "github.com/hyperspike/gitdb/api/gen/gitdb/hook/v1"

	"github.com/hyperspike/hagane/internal/rules"
	"github.com/hyperspike/hagane/internal/signing"
	"github.com/hyperspike/hagane/internal/store/db"
)

// check applies the commit rules in want to what an update brings onto
// its ref: every commit from its new tip that the ref didn't have, the
// push's own and those already in the repo alike (a branch moved to
// another's commits is checked as a push of them would be). It says why
// the update is refused, or "".
//
// A rule without parameters is asked once, whichever rulesets have it; a
// push rule once for each ruleset, as each has its own parameters.
func (c commitCheck) check(ctx context.Context, u *hookv1.RefUpdate, want []string) (string, error) {
	type group struct {
		key         string
		block, eval []rules.Hit
	}
	var groups []*group
	var probes []probe
	byKey := map[string]*group{}
	sets := map[string]rules.Ruleset{}
	for _, rs := range c.sets {
		sets[rs.ID] = rs
	}
	for _, rule := range want {
		b, e := rules.CommitHitsFor(c.sets, c.repo, u.GetRefName(), c.agent, rule)
		for i, h := range append(slices.Clone(b), e...) {
			key := rule
			if rules.IsPushRule(rule) {
				key = h.RulesetID + "/" + rule
			}
			g := byKey[key]
			if g == nil {
				g = &group{key: key}
				byKey[key] = g
				groups = append(groups, g)
				pr := c.probeFor(ctx, rule, sets[h.RulesetID])
				pr.key = key
				probes = append(probes, pr)
			}
			if i < len(b) {
				g.block = append(g.block, h)
			} else {
				g.eval = append(g.eval, h)
			}
		}
	}
	if len(probes) == 0 {
		return "", nil
	}
	whys, err := c.walk(ctx, u, probes)
	if err != nil {
		return "", err
	}
	var refuse []string
	for _, g := range groups {
		why := whys[g.key]
		if why == "" {
			continue
		}
		if c.auditAs != 0 {
			if err := c.p.auditEvaluated(ctx, c.auditAs, c.push.GetRepoId(), "update", u.GetRefName(), g.eval); err != nil {
				return "", err
			}
		}
		if len(g.block) > 0 {
			refuse = append(refuse, g.block[0].Message()+" ("+why+")")
		}
	}
	return strings.Join(refuse, "; "), nil
}

// checkHidden refuses an agent's update that brings a commit of its own
// (one new in this push) changing a path hidden from agents: adding,
// changing or deleting it. Commits the repo had already are others' work,
// and an agent may bring them onto its branch.
func (c commitCheck) checkHidden(ctx context.Context, u *hookv1.RefUpdate) (string, error) {
	if c.hidden == nil || zeroOID(u.GetNewOid()) {
		return "", nil
	}
	fresh, err := c.objs.newCommits()
	if err != nil {
		return "", err
	}
	const key = "agent-hidden"
	pr := probe{key: key, files: true, test: func(_ *walker, cm *commit) (string, error) {
		if !fresh[cm.oid] {
			return "", nil
		}
		for _, ch := range cm.changes {
			if c.hidden.Hidden(ch.path) {
				return fmt.Sprintf("%s changes %s, which is hidden from agents: an agent can't change it", cm.short, ch.path), nil
			}
		}
		return "", nil
	}}
	whys, err := c.walk(ctx, u, []probe{pr})
	if err != nil {
		return "", err
	}
	return whys[key], nil
}

// probe is one question a walk asks of each commit it reads: why the
// commit offends, or "". files says it reads the commit's changes.
type probe struct {
	key   string
	files bool
	test  func(w *walker, cm *commit) (string, error)
}

// commit is a commit a walk reads.
type commit struct {
	oid, short string
	raw        []byte
	parents    []string
	changes    []change // when a probe has files
}

// change is a path a commit changes, with what it has there now: no oid
// when the commit deletes it.
type change struct {
	path, oid, mode string
}

func (ch change) blob() bool { return ch.oid != "" && ch.mode != "160000" }

// probeFor is rule's probe, with rs's parameters for a push rule.
func (c commitCheck) probeFor(ctx context.Context, rule string, rs rules.Ruleset) probe {
	switch rule {
	case rules.RequiredLinearHistory:
		return probe{test: func(_ *walker, cm *commit) (string, error) {
			if len(cm.parents) > 1 {
				return cm.short + " is a merge", nil
			}
			return "", nil
		}}
	case rules.RequiredSignatures:
		var forge []signing.Key
		loaded := false
		repo := c.push.GetRepoId()
		lookup := func(ids []string) ([]signing.Owned, error) {
			rows, err := c.p.q.GitdbCommitKeysFor(ctx, db.GitdbCommitKeysForParams{GitdbRepo: repo, Ids: ids})
			if err != nil {
				return nil, err
			}
			out := make([]signing.Owned, len(rows))
			for i, r := range rows {
				out[i] = signing.Owned{Key: signing.Key{Kind: r.Kind, Fingerprint: r.Fingerprint, KeyIDs: ids, Public: r.PublicKey},
					Login: r.Login, Emails: r.Emails, Confirmed: r.Confirmed}
			}
			return out, nil
		}
		return probe{test: func(w *walker, cm *commit) (string, error) {
			if !loaded {
				var err error
				if forge, err = c.p.forgeKeys(ctx, w.history); err != nil {
					return "", err
				}
				loaded = true
			}
			sig, payload := signing.SplitCommit(cm.raw, w.sha256)
			res, err := signing.Check(sig, payload, forge, lookup, time.Now())
			if err != nil || res.Verified {
				return "", err
			}
			why := cm.short + " isn't verified: " + strings.ReplaceAll(res.Reason, "_", " ")
			if res.Reason == "unconfirmed_key" {
				why += " (" + res.Signer + " must confirm it under Settings, SSH and GPG keys)"
			}
			return why, nil
		}}
	}
	files := rules.FileParams{}
	if rs.Files != nil {
		files = *rs.Files
	}
	each := func(f func(w *walker, cm *commit, ch change) (string, error)) probe {
		return probe{files: true, test: func(w *walker, cm *commit) (string, error) {
			for _, ch := range cm.changes {
				if why, err := f(w, cm, ch); why != "" || err != nil {
					return why, err
				}
			}
			return "", nil
		}}
	}
	switch rule {
	case rules.MaxFileSize:
		limit := int64(files.MaxFileSize) << 20
		return each(func(w *walker, cm *commit, ch change) (string, error) {
			if !ch.blob() || limit <= 0 {
				return "", nil
			}
			n, err := w.size(ch.oid)
			if err != nil || n <= limit {
				return "", err
			}
			return fmt.Sprintf("%s's %s is %s, over %d MiB", cm.short, ch.path, mib(n), files.MaxFileSize), nil
		})
	case rules.FilePathRestriction:
		return each(func(_ *walker, cm *commit, ch change) (string, error) {
			if g := files.PathRestricted(ch.path); g != "" {
				return fmt.Sprintf("%s changes %s, which matches %s", cm.short, ch.path, g), nil
			}
			return "", nil
		})
	case rules.FileExtensionRestriction:
		return each(func(_ *walker, cm *commit, ch change) (string, error) {
			if ch.oid == "" {
				return "", nil // removing such a file is welcome
			}
			if e := files.ExtensionRestricted(ch.path); e != "" {
				return fmt.Sprintf("%s adds %s, a %s file", cm.short, ch.path, e), nil
			}
			return "", nil
		})
	case rules.MaxFilePathLength:
		return each(func(_ *walker, cm *commit, ch change) (string, error) {
			if ch.oid == "" || files.MaxPathLength <= 0 || len(ch.path) <= files.MaxPathLength {
				return "", nil
			}
			return fmt.Sprintf("%s adds a path of %d bytes, over %d: %.60s…", cm.short, len(ch.path), files.MaxPathLength, ch.path), nil
		})
	case rules.CommitMessagePattern, rules.CommitAuthorEmailPattern, rules.CommitterEmailPattern:
		p := rs.Patterns[rule]
		ok := p.Matcher()
		what := map[string]string{rules.CommitMessagePattern: "message", rules.CommitAuthorEmailPattern: "author's email",
			rules.CommitterEmailPattern: "committer's email"}[rule]
		return probe{test: func(_ *walker, cm *commit) (string, error) {
			h := parseHeader(cm.raw)
			s := map[string]string{rules.CommitMessagePattern: h.message, rules.CommitAuthorEmailPattern: h.authorEmail,
				rules.CommitterEmailPattern: h.committerEmail}[rule]
			if ok(s) {
				return "", nil
			}
			if p.Name != "" {
				return fmt.Sprintf("%s's %s fails %q", cm.short, what, p.Name), nil
			}
			return fmt.Sprintf("%s's %s %s", cm.short, what, p.Describe()), nil
		}}
	}
	return probe{test: func(*walker, *commit) (string, error) { return "", nil }}
}

func mib(n int64) string {
	return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MiB"
}

// Caps on what one update's walk reads.
const (
	maxWalk  = 5000  // commits
	maxTrees = 20000 // trees, for the file rules
)

var errTooMuch = errors.New("too much to check")

// walker is one update's walk: what it has read.
type walker struct {
	objs    objects
	history History
	sha256  bool
	trees   int
	treeOf  map[string]string // commit → its tree
	sizes   map[string]int64  // the push's new blobs
}

// walk walks the commits an update brings onto its ref, newest first, and
// says for each probe why the first offending commit offends, or nothing
// when none does. It stops at the old tip and at what the ref already had
// (an ancestor of the old tip), or for a new branch at what the default
// branch has. A push's own commits are never ancestors, so only commits
// already in the repo are asked about.
func (c commitCheck) walk(ctx context.Context, u *hookv1.RefUpdate, probes []probe) (map[string]string, error) {
	whys := map[string]string{}
	all := func(why string) map[string]string {
		for _, p := range probes {
			if whys[p.key] == "" {
				whys[p.key] = why
			}
		}
		return whys
	}
	hp := c.p.history.Load()
	if hp == nil {
		return all("nothing to check its commits with"), nil
	}
	h := *hp
	repo := c.push.GetRepoId()
	stop := u.GetOldOid()
	if zeroOID(stop) {
		stop = ""
		if def := "refs/heads/" + c.repo.DefaultBranch; c.repo.DefaultBranch != "" && u.GetRefName() != def {
			tip, ok, err := h.BranchTip(ctx, repo, c.repo.DefaultBranch)
			if err != nil {
				return nil, err
			}
			if ok {
				stop = tip
			}
		}
	}
	fresh, err := c.objs.newCommits()
	if err != nil {
		return nil, err
	}
	w := &walker{objs: c.objs, history: h, sha256: c.push.GetObjectFormat() == "sha256", treeOf: map[string]string{}}
	pending := func() (left, files bool) {
		for _, p := range probes {
			if whys[p.key] == "" {
				left = true
				files = files || p.files
			}
		}
		return left, files
	}
	seen, todo := map[string]bool{}, []string{u.GetNewOid()}
	for len(todo) > 0 {
		left, files := pending()
		if !left {
			break
		}
		oid := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if seen[oid] || oid == stop {
			continue
		}
		seen[oid] = true
		if !fresh[oid] && stop != "" {
			had, err := h.IsAncestor(ctx, repo, oid, stop)
			if err != nil {
				return nil, err
			}
			if had {
				continue
			}
		}
		if len(seen) > maxWalk {
			return all("more than " + strconv.Itoa(maxWalk) + " commits to check: push them in smaller steps"), nil
		}
		raw, err := c.objs.read(oid)
		if err != nil {
			return nil, err
		}
		cm := &commit{oid: oid, short: oid[:min(12, len(oid))], raw: raw, parents: commitParents(raw)}
		if files {
			if cm.changes, err = w.changes(cm); errors.Is(err, errTooMuch) {
				return all("more than " + strconv.Itoa(maxTrees) + " trees to check: push in smaller steps"), nil
			} else if err != nil {
				return nil, err
			}
		}
		for _, p := range probes {
			if whys[p.key] != "" || (p.files && !files) {
				continue
			}
			why, err := p.test(w, cm)
			if errors.Is(err, errTooMuch) {
				return all("too much to check: push in smaller steps"), nil
			} else if err != nil {
				return nil, err
			}
			whys[p.key] = why
		}
		todo = append(todo, cm.parents...)
	}
	return whys, nil
}

// changes are the paths a commit changes: against its parent, against
// the empty tree for a root commit, and for a merge the paths it changes
// against every parent (what the merge itself brings, not what it joins).
func (w *walker) changes(cm *commit) ([]change, error) {
	tree := headerTree(cm.raw)
	w.treeOf[cm.oid] = tree
	if len(cm.parents) == 0 {
		var out []change
		return out, w.diff("", tree, "", &out)
	}
	var out []change
	for i, p := range cm.parents {
		pt, err := w.commitTree(p)
		if err != nil {
			return nil, err
		}
		var these []change
		if err := w.diff("", tree, pt, &these); err != nil {
			return nil, err
		}
		if i == 0 {
			out = these
			continue
		}
		in := map[string]bool{}
		for _, ch := range these {
			in[ch.path] = true
		}
		out = slices.DeleteFunc(out, func(ch change) bool { return !in[ch.path] })
	}
	return out, nil
}

func (w *walker) commitTree(oid string) (string, error) {
	if t, ok := w.treeOf[oid]; ok {
		return t, nil
	}
	raw, err := w.objs.read(oid)
	if err != nil {
		return "", err
	}
	if raw == nil {
		return "", fmt.Errorf("commit %s is missing", oid)
	}
	w.treeOf[oid] = headerTree(raw)
	return w.treeOf[oid], nil
}

// entry is a tree's entry.
type entry struct{ name, mode, oid string }

func (e entry) tree() bool { return e.mode == "40000" }

func (w *walker) tree(oid string) ([]entry, error) {
	if oid == "" {
		return nil, nil
	}
	if w.trees++; w.trees > maxTrees {
		return nil, errTooMuch
	}
	data, err := w.objs.read(oid)
	if err != nil {
		return nil, err
	}
	if data == nil {
		return nil, fmt.Errorf("tree %s is missing", oid)
	}
	n := 20
	if w.sha256 {
		n = 32
	}
	var out []entry
	for len(data) > 0 {
		sp, nul := bytes.IndexByte(data, ' '), bytes.IndexByte(data, 0)
		if sp < 0 || nul < sp || nul+1+n > len(data) {
			return nil, fmt.Errorf("tree %s is malformed", oid)
		}
		out = append(out, entry{mode: string(data[:sp]), name: string(data[sp+1 : nul]), oid: hex.EncodeToString(data[nul+1 : nul+1+n])})
		data = data[nul+1+n:]
	}
	return out, nil
}

// diff appends what differs between trees nt (now) and ot (before) under
// prefix; either may be "", the empty tree. Equal subtrees aren't read.
func (w *walker) diff(prefix, nt, ot string, out *[]change) error {
	if nt == ot {
		return nil
	}
	ne, err := w.tree(nt)
	if err != nil {
		return err
	}
	oe, err := w.tree(ot)
	if err != nil {
		return err
	}
	old := make(map[string]entry, len(oe))
	for _, e := range oe {
		old[e.name] = e
	}
	join := func(name string) string {
		if prefix == "" {
			return name
		}
		return prefix + "/" + name
	}
	for _, e := range ne {
		p := join(e.name)
		o, had := old[e.name]
		delete(old, e.name)
		if had && o == e {
			continue
		}
		if e.tree() {
			before := ""
			if had && o.tree() {
				before = o.oid
			} else if had {
				*out = append(*out, change{path: p})
			}
			if err := w.diff(p, e.oid, before, out); err != nil {
				return err
			}
			continue
		}
		if had && o.tree() {
			if err := w.diff(p, "", o.oid, out); err != nil {
				return err
			}
		}
		*out = append(*out, change{path: p, oid: e.oid, mode: e.mode})
	}
	for _, o := range oe {
		if _, gone := old[o.name]; !gone {
			continue
		}
		if o.tree() {
			if err := w.diff(join(o.name), "", o.oid, out); err != nil {
				return err
			}
			continue
		}
		*out = append(*out, change{path: join(o.name)})
	}
	return nil
}

// size is a blob's size: from the push's list for its own, from gitdb for
// one the repo has.
func (w *walker) size(oid string) (int64, error) {
	if w.sizes == nil {
		w.sizes = map[string]int64{}
		blobs, err := w.objs.newBlobs()
		if err != nil {
			return 0, err
		}
		for _, b := range blobs {
			w.sizes[b.oid] = b.size
		}
	}
	if n, ok := w.sizes[oid]; ok {
		return n, nil
	}
	n, err := w.objs.sizeOf(oid)
	if err == nil {
		w.sizes[oid] = n
	}
	return n, err
}

// header is what the push rules read of a commit.
type header struct {
	message, authorEmail, committerEmail string
}

func parseHeader(raw []byte) header {
	var h header
	head, msg, _ := strings.Cut(string(raw), "\n\n")
	h.message = strings.TrimRight(msg, "\n")
	for _, line := range strings.Split(head, "\n") {
		if v, ok := strings.CutPrefix(line, "author "); ok {
			h.authorEmail = emailOf(v)
		} else if v, ok := strings.CutPrefix(line, "committer "); ok {
			h.committerEmail = emailOf(v)
		}
	}
	return h
}

// emailOf is the email of an author or committer line: "Name <email> ts tz".
func emailOf(v string) string {
	end := strings.LastIndexByte(v, '>')
	if end < 0 {
		return ""
	}
	start := strings.LastIndexByte(v[:end], '<')
	if start < 0 {
		return ""
	}
	return v[start+1 : end]
}

// headerTree is a commit's tree.
func headerTree(raw []byte) string {
	line, _, _ := strings.Cut(string(raw), "\n")
	t, _ := strings.CutPrefix(line, "tree ")
	return t
}
