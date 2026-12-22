package client

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncSettingsNames(t *testing.T) {
	session, other := emptyRepo(t), emptyRepo(t)
	st := Settings{Server: "https://cb", Scope: "lan/default", Repo: "codeboard", Token: "t"}
	for _, tc := range []struct {
		name        string
		r           *Repo
		scope, repo string
		want        Settings
	}{
		{"this worktree keeps the session's name", session, "", "", st},
		{"another repository is named for its directory", other, "", "",
			Settings{Server: "https://cb", Scope: "lan/default", Repo: filepath.Base(other.Root), Token: "t"}},
		{"names given win", other, "acme/web", "shop",
			Settings{Server: "https://cb", Scope: "acme/web", Repo: "shop", Token: "t"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := syncSettings(st, session, tc.r, tc.scope, tc.repo)
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	if _, err := syncSettings(Settings{Server: "s", Token: "t"}, session, other, "", ""); err == nil {
		t.Fatal("no scope at all was accepted")
	}
}

func TestSyncerForChoosesSyncer(t *testing.T) {
	session, other := emptyRepo(t), emptyRepo(t)
	own := &Syncer{Repo: session, Scope: "lan/default", RepoName: "codeboard"}
	var opened []string
	o := ProxyOptions{RepoRoot: session.Root, Syncer: own, OpenSyncer: func(dir, scope, repo string) (*Syncer, error) {
		opened = append(opened, dir+"|"+scope+"|"+repo)
		r, err := OpenRepo(dir)
		if err != nil {
			return nil, err
		}
		return &Syncer{Repo: r}, nil
	}}
	// This worktree, as the session addresses it: the watcher's syncer.
	for _, in := range []SyncRequest{{}, {Force: true}, {Path: session.Root, Repo: "codeboard"}, {Path: "."}} {
		if s, err := syncerFor(o, in); err != nil || s != own {
			t.Fatalf("%+v: got %v, %v; want the session's syncer", in, s, err)
		}
	}
	if len(opened) != 0 {
		t.Fatalf("opened one-off syncers: %v", opened)
	}
	// This worktree under another name, and another repository by a path
	// relative to the worktree (not the daemon's directory): one-off ones.
	rel, err := filepath.Rel(session.Root, other.Root)
	if err != nil {
		t.Fatal(err)
	}
	if s, err := syncerFor(o, SyncRequest{Repo: "renamed"}); err != nil || s == own {
		t.Fatalf("renamed: %v %v", s, err)
	}
	if s, err := syncerFor(o, SyncRequest{Path: rel}); err != nil || s.Repo.Root != other.Root {
		t.Fatalf("relative path: %v %v", s, err)
	}
	// Not a repository: the error reaches the caller.
	if _, err := syncerFor(o, SyncRequest{Path: t.TempDir()}); err == nil {
		t.Fatal("a directory outside any git repository was accepted")
	}
	if _, err := syncerFor(ProxyOptions{OpenSyncer: o.OpenSyncer}, SyncRequest{}); err == nil ||
		!strings.Contains(err.Error(), "path is required") {
		t.Fatalf("no worktree and no path: %v", err)
	}
}
