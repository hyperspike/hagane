package client

import (
	"github.com/go-git/go-billy/v5/osfs"
	gitclient "github.com/go-git/go-git/v5/plumbing/transport/client"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
)

// go-git v5's file:// transport runs the git-upload-pack and
// git-receive-pack binaries. Serve file:// in process instead, so nothing
// that links go-git ever needs or runs a git binary
// (docs/codeboard/decisions/git-library.md). The git mirror installed this
// before it was removed; the client is now the package that links go-git.
func init() {
	gitclient.InstallProtocol("file", server.NewClient(server.NewFilesystemLoader(osfs.New(""))))
}
