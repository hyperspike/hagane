package gitdb

import (
	"context"
	"errors"
	"io"
	"time"

	gitv1 "github.com/hyperspike/gitdb/api/gen/gitdb/git/v1"
	"google.golang.org/protobuf/types/known/durationpb"

	"github.com/hyperspike/hagane/internal/importer"
	"github.com/hyperspike/hagane/internal/server"
)

// bundleChunk is how much of a bundle each message carries.
const bundleChunk = 1 << 20

// ImportBundle implements server.BundleImporter: a bundle's refs and
// history, applied as ImportFetch applies a remote's, with the secret scan
// (gitdb's ImportBundle).
func (g *Git) ImportBundle(ctx context.Context, repo int64, bundle io.Reader) (importer.Fetched, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := gitv1.NewMirrorServiceClient(g.c.Conn()).ImportBundle(as(ctx))
	if err != nil {
		return importer.Fetched{}, statusError(err)
	}
	first := &gitv1.ImportBundleRequest{Header: write(server.RepoKey{GitdbID: repo}), Timeout: durationpb.New(11 * time.Hour)}
	buf := make([]byte, bundleChunk)
	for {
		n, rerr := io.ReadFull(bundle, buf)
		if n > 0 || first != nil {
			msg := first
			if msg == nil {
				msg = &gitv1.ImportBundleRequest{}
			}
			first = nil
			msg.Data = append([]byte(nil), buf[:n]...)
			if err := st.Send(msg); err != nil {
				_, err = st.CloseAndRecv() // the server's reason
				return importer.Fetched{}, statusError(err)
			}
		}
		if errors.Is(rerr, io.EOF) || errors.Is(rerr, io.ErrUnexpectedEOF) {
			break
		}
		if rerr != nil {
			return importer.Fetched{}, rerr
		}
	}
	res, err := st.CloseAndRecv()
	if err != nil {
		return importer.Fetched{}, statusError(err)
	}
	return importer.Fetched{Generation: res.GetHeader().GetGeneration(), Changed: len(res.GetChanges())}, nil
}

var _ server.BundleImporter = (*Git)(nil)
