package server

import (
	"bufio"
	"context"
	"io"
	"maps"
	"net/http"
	"strings"

	"github.com/hyperspike/hagane/internal/importer"
)

var _ importer.Git = (*FakeGit)(nil)

func (g *FakeGit) byGid(gid int64) (string, *fakeRepo, error) {
	for id, r := range g.repos {
		if gid != 0 && r.gid == gid {
			return id, r, nil
		}
	}
	return "", nil, problem(http.StatusNotFound, "not_found", "gitdb has no such repository.")
}

// ImportCreate implements importer.Git.
func (g *FakeGit) ImportCreate(ctx context.Context, id, org string) (int64, error) {
	g.mu.Lock()
	r := g.repos[id]
	g.mu.Unlock()
	if r != nil {
		return r.gid, nil
	}
	return g.CreateRepo(ctx, NewRepo{ID: id, Org: org, Name: "import-" + id, ObjectFormat: "sha1", DefaultBranch: importNoBranch})
}

// ImportName implements importer.Git.
func (g *FakeGit) ImportName(ctx context.Context, gid int64, name string) error {
	g.mu.Lock()
	id, _, err := g.byGid(gid)
	g.mu.Unlock()
	if err != nil {
		return err
	}
	return g.RenameRepo(ctx, RepoKey{ID: id}, name, 0)
}

// ImportFetch implements importer.Git, from Remotes.
func (g *FakeGit) ImportFetch(ctx context.Context, gid int64, f importer.Fetch) (importer.Fetched, error) {
	if g.Fetch != nil {
		if err := g.Fetch(ctx, f); err != nil {
			return importer.Fetched{}, err
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	id, r, err := g.byGid(gid)
	if err != nil {
		return importer.Fetched{}, err
	}
	src, ok := g.Remotes[f.URL]
	if !ok {
		return importer.Fetched{}, problem(http.StatusConflict, "failed_precondition", "The remote has no such repository.")
	}
	var us []RefUpdate
	for _, spec := range f.Refspecs {
		from, to, _ := strings.Cut(strings.TrimPrefix(spec, "+"), ":")
		prefix, suffix, _ := strings.Cut(from, "*")
		have := r.branches
		switch {
		case !strings.HasPrefix(prefix, "refs/heads/") && prefix != "refs/tags/":
			toPrefix, toSuffix, _ := strings.Cut(to, "*")
			g.fetchPulls(r, src, prefix, suffix, toPrefix, toSuffix, f.Prune, &us)
			continue
		case prefix == "refs/tags/":
			have = r.tags
		}
		for ref, readme := range src {
			name, ok := strings.CutPrefix(ref, prefix)
			if !ok || (!strings.Contains(spec, "*") && ref != prefix) {
				continue
			}
			if c := r.commits[have[name]]; c != nil && c.message == readme {
				continue
			}
			old := have[name]
			r.commit(fakeChange{branch: "import/tmp", message: readme, set: map[string]string{"README.md": readme}}, g.clock())
			tip := r.branches["import/tmp"]
			delete(r.branches, "import/tmp")
			have[name] = tip
			us = append(us, RefUpdate{Name: ref, Old: old, New: tip})
		}
		for name, old := range have {
			if _, ok := src[prefix+name]; !ok && f.Prune {
				if prefix == "refs/heads/" && name == r.head {
					return importer.Fetched{}, problem(http.StatusConflict, "failed_precondition", "the default branch can't be deleted")
				}
				delete(have, name)
				us = append(us, RefUpdate{Name: prefix + name, Old: old})
			}
		}
	}
	if len(us) > 0 {
		r.gen++
		g.record(id, r, "api", 0, us...)
	}
	return importer.Fetched{Generation: r.gen, Changed: len(us)}, nil
}

// fetchPulls brings the heads of pull requests (or GitLab's merge
// requests), each a commit on main, from prefix*suffix there to
// toPrefix*toSuffix here.
func (g *FakeGit) fetchPulls(r *fakeRepo, src map[string]string, prefix, suffix, toPrefix, toSuffix string, prune bool, us *[]RefUpdate) {
	if r.refs == nil {
		r.refs = map[string]string{}
	}
	in := func(ref string) bool { return strings.HasPrefix(ref, prefix) && strings.HasSuffix(ref, suffix) }
	here := func(ref string) string {
		return toPrefix + strings.TrimSuffix(strings.TrimPrefix(ref, prefix), suffix) + toSuffix
	}
	there := map[string]bool{}
	for ref, text := range src {
		if !in(ref) {
			continue
		}
		dst := here(ref)
		there[dst] = true
		if old := r.refs[dst]; r.commits[old] == nil || r.commits[old].message != text {
			r.commit(fakeChange{branch: "import/tmp", from: "main", message: text, set: map[string]string{"change.txt": text}}, g.clock())
			r.refs[dst] = r.branches["import/tmp"]
			delete(r.branches, "import/tmp")
			*us = append(*us, RefUpdate{Name: dst, Old: old, New: r.refs[dst]})
		}
	}
	for ref, old := range r.refs {
		if prune && strings.HasPrefix(ref, toPrefix) && strings.HasSuffix(ref, toSuffix) && !there[ref] {
			delete(r.refs, ref)
			*us = append(*us, RefUpdate{Name: ref, Old: old})
		}
	}
}

// ImportScan implements importer.Git.
func (g *FakeGit) ImportScan(context.Context, int64) (importer.Scan, error) {
	if g.Scan != nil {
		return g.Scan(), nil
	}
	return importer.Scan{Done: true}, nil
}

// ImportFiles implements importer.Git, from Files.
func (g *FakeGit) ImportFiles(_ context.Context, gid int64) ([]importer.File, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	_, r, err := g.byGid(gid)
	if err != nil {
		return nil, false, err
	}
	_, name, _ := strings.Cut(r.path, "/")
	return g.Files[name], true, nil
}

var _ BundleImporter = (*FakeGit)(nil)

// ImportBundle implements BundleImporter for a bundle as FakeGit.Bundle
// writes it: its refs, whose commits are another of this fake's repos'.
func (g *FakeGit) ImportBundle(_ context.Context, gid int64, bundle io.Reader) (importer.Fetched, error) {
	sc := bufio.NewScanner(bundle)
	if !sc.Scan() || sc.Text() != "# v2 git bundle" {
		return importer.Fetched{}, problem(http.StatusBadRequest, "invalid_argument", "That isn't a v2 git bundle.")
	}
	refs := map[string]string{}
	for sc.Scan() && sc.Text() != "" {
		sha, ref, ok := strings.Cut(sc.Text(), " ")
		if !ok || strings.HasPrefix(sha, "-") {
			return importer.Fetched{}, problem(http.StatusBadRequest, "invalid_argument", "The bundle has prerequisites.")
		}
		refs[ref] = sha
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	id, r, err := g.byGid(gid)
	if err != nil {
		return importer.Fetched{}, err
	}
	var us []RefUpdate
	for ref, sha := range refs {
		var from *fakeRepo
		for _, o := range g.repos {
			if o.commits[sha] != nil {
				from = o
				break
			}
		}
		if from == nil {
			return importer.Fetched{}, problem(http.StatusBadRequest, "invalid_argument", "The bundle lacks "+sha+".")
		}
		maps.Copy(r.commits, from.commits)
		if name, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
			r.branches[name] = sha
		} else if name, ok := strings.CutPrefix(ref, "refs/tags/"); ok {
			r.tags[name] = sha
		}
		us = append(us, RefUpdate{Name: ref, New: sha})
	}
	if len(us) > 0 {
		r.gen++
		g.record(id, r, "api", 0, us...)
	}
	return importer.Fetched{Generation: r.gen, Changed: len(us)}, nil
}
