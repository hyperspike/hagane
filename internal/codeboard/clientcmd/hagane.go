package clientcmd

import (
	"flag"
	"os"

	hagane "github.com/hyperspike/hagane/client"
	"github.com/hyperspike/hagane/internal/codeboard/client"
	"github.com/hyperspike/hagane/internal/codeboard/version"
)

// haganeFlags are the commands' --url and --repo, over HAGANE_URL and
// HAGANE_REPO.
type haganeFlags struct{ url, repo *string }

func addHaganeFlags(fs *flag.FlagSet) haganeFlags {
	url, repo := sessionFlags(fs)
	return haganeFlags{url, repo}
}

// rest opens the repository containing dir and Hagane's REST API for it,
// as HAGANE_TOKEN.
func (f haganeFlags) rest(dir string) (client.Settings, *client.Repo, *hagane.ClientWithResponses, error) {
	st, repo, err := client.ResolveSettings(client.SessionConfig{Dir: dir, URL: *f.url, Repo: *f.repo, Getenv: os.Getenv,
		Mode: client.ModeMCP, UserAgent: userAgent(), Version: version.Version})
	if err != nil {
		return st, nil, nil, err
	}
	rt, err := client.TransportWithCA(st.CAFile)
	if err != nil {
		return st, nil, nil, err
	}
	c, err := st.REST(rt, userAgent())
	return st, repo, c, err
}

func ptr[T any](v T) *T { return &v }

func val[T any](p *T) T {
	var zero T
	if p == nil {
		return zero
	}
	return *p
}
