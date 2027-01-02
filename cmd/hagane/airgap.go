package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/codeboard/advisory"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
)

// graphAdvisories is hagane graph advisories fetch|import: OSV's
// advisories carried into an air-gapped cell as files
// (docs/design/shipping.md, decision 21).
//
//	hagane graph advisories fetch --out DIR [--url OSV]   on a connected machine
//	hagane graph advisories import DIR                    inside, as the graph's
//	                                                      reference role
//	                                                      (HAGANE_GRAPH_REFERENCE_DATABASE_URL)
func graphAdvisories(ctx context.Context, args []string, out io.Writer) error {
	usage := errors.New("usage: hagane graph advisories fetch --out DIR [--url OSV] | import DIR")
	if len(args) == 0 {
		return usage
	}
	switch args[0] {
	case "fetch":
		fs := flag.NewFlagSet("graph advisories fetch", flag.ContinueOnError)
		dir := fs.String("out", "", "where to write <ecosystem>.zip")
		base := fs.String("url", reference.DefaultOSV, "OSV, or a mirror of it")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		if *dir == "" {
			return usage
		}
		if err := os.MkdirAll(*dir, 0o755); err != nil { // #nosec G301 -- the advisory mirror holds public OSV data, for other users to serve
			return err
		}
		client := &http.Client{Timeout: 30 * time.Minute}
		for _, eco := range advisory.Ecosystems() {
			if err := fetchOSV(ctx, client, strings.TrimSuffix(*base, "/")+"/"+advisory.OSVEcosystem(eco)+"/all.zip", filepath.Join(*dir, eco+".zip")); err != nil {
				return fmt.Errorf("%s: %w", eco, err)
			}
			fmt.Fprintln(out, "fetched", eco)
		}
		return nil
	case "import":
		if len(args) != 2 {
			return usage
		}
		dsn, err := env("HAGANE_GRAPH_REFERENCE_DATABASE_URL")
		if err != nil {
			return err
		}
		pool, err := pgxpool.New(ctx, dsn)
		if err != nil {
			return err
		}
		defer pool.Close()
		tier, err := reference.LoadTier(ctx, pool)
		if err != nil {
			return err
		}
		n := 0
		for _, eco := range advisory.Ecosystems() {
			f, err := os.Open(filepath.Join(args[1], eco+".zip")) // #nosec G304 G703 -- the directory the operator names on the command line; eco is one of advisory.Ecosystems()
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			st, err := f.Stat()
			if err != nil {
				return errors.Join(err, f.Close())
			}
			res, err := reference.ImportAdvisories(ctx, pool, tier, eco, f, st.Size())
			_ = f.Close()
			if err != nil {
				return fmt.Errorf("%s: %w", eco, err)
			}
			n++
			fmt.Fprintf(out, "%s: %d advisories\n", eco, res.Records)
		}
		if n == 0 {
			return fmt.Errorf("no <ecosystem>.zip in %s (ecosystems: %s)", args[1], strings.Join(advisory.Ecosystems(), ", "))
		}
		return nil
	}
	return usage
}

func fetchOSV(ctx context.Context, client *http.Client, from, to string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, from, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", from, resp.Status)
	}
	tmp := to + ".part"
	f, err := os.Create(tmp) // #nosec G304 -- to is a file in the directory the operator names with -dir
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		return errors.Join(err, f.Close(), os.Remove(tmp))
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, to)
}

// airgapCmd is hagane airgap check [--probe] (decision 22): every host
// the settings would have Hagane reach, and with --probe whether a public
// address answers, which a cell meant to be air-gapped must not.
func airgapCmd(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] != "check" {
		return errors.New("usage: hagane airgap check [--probe]")
	}
	probe := slices.Contains(args[1:], "--probe")
	hosts := outboundHosts(os.Environ())
	fmt.Fprintf(out, "HAGANE_AIRGAPPED=%v\n\n", airgapped())
	public := 0
	for _, h := range hosts {
		mark := ""
		if h.public {
			mark, public = "  <- public", public+1
		}
		fmt.Fprintf(out, "%-40s %s%s\n", h.setting, h.host, mark)
	}
	if !probe {
		if public > 0 && airgapped() {
			return fmt.Errorf("%d settings name public hosts", public)
		}
		return nil
	}
	fmt.Fprintln(out)
	d := net.Dialer{Timeout: 5 * time.Second}
	c, err := d.DialContext(ctx, "tcp", "1.1.1.1:443")
	if err != nil {
		fmt.Fprintln(out, "probe: the internet isn't reachable (1.1.1.1:443):", err)
	} else {
		_ = c.Close()
		fmt.Fprintln(out, "probe: the internet IS reachable (1.1.1.1:443)")
		if airgapped() {
			return errors.New("HAGANE_AIRGAPPED=1, but this machine can reach the internet")
		}
	}
	if public > 0 && airgapped() {
		return fmt.Errorf("%d settings name public hosts", public)
	}
	return nil
}

type outbound struct {
	setting, host string
	public        bool
}

// outboundHosts are the hosts environ's settings name, and the public
// defaults that apply while they're unset.
func outboundHosts(environ []string) []outbound {
	set := map[string]string{}
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(k, "HAGANE_") && v != "" {
			set[k] = v
		}
	}
	var out []outbound
	add := func(setting, raw string) {
		for _, one := range strings.Split(raw, ",") {
			one = strings.TrimSpace(one)
			if k, v, ok := strings.Cut(one, "="); ok && !strings.Contains(k, ":") {
				one = v // eco=url
			}
			u, err := url.Parse(one)
			if err != nil || u.Hostname() == "" {
				continue
			}
			out = append(out, outbound{setting, u.Host, isPublic(u.Hostname())})
		}
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if strings.HasSuffix(k, "_URL") || strings.HasSuffix(k, "_URLS") || k == "HAGANE_GRAPH_REFERENCE_REGISTRIES" || k == "HAGANE_GRAPH_REFERENCE_CARGO_INDEX" {
			add(k, set[k])
		}
	}
	// The defaults that reach out while their setting is unset.
	if !airgapped() {
		if set["HAGANE_GRAPH_REFERENCE_REGISTRIES"] == "" && set["HAGANE_GRAPH_REFERENCE_FETCH"] != "off" {
			for _, r := range referenceRegistries {
				add("(default) HAGANE_GRAPH_REFERENCE_REGISTRIES", r.url)
			}
		}
		if set["HAGANE_GRAPH_ADVISORIES_URL"] == "" && set["HAGANE_GRAPH_ADVISORIES"] != "off" {
			add("(default) HAGANE_GRAPH_ADVISORIES_URL", reference.DefaultOSV)
		}
		if set["HAGANE_ACTIONS_DEFAULT_URL"] == "" {
			add("(default) HAGANE_ACTIONS_DEFAULT_URL", "https://github.com")
		}
	}
	if set["HAGANE_GRAPH_REFERENCE_REGISTRIES"] != "" && set["HAGANE_GRAPH_REFERENCE_GOSUMDB"] == "" && strings.Contains(set["HAGANE_GRAPH_REFERENCE_REGISTRIES"], "go=") {
		add("(default) HAGANE_GRAPH_REFERENCE_GOSUMDB", "https://sum.golang.org")
	}
	return out
}

// isPublic says host is on the internet: not loopback, private, link-local
// or a single-label or .local/.internal/.cluster.local name.
func isPublic(host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified())
	}
	h := strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.Contains(h, ".") || h == "localhost" {
		return false
	}
	for _, s := range []string{".local", ".internal", ".lan", ".svc", ".cluster.local", ".home.arpa", ".corp", ".intranet"} {
		if strings.HasSuffix(h, s) {
			return false
		}
	}
	return true
}
