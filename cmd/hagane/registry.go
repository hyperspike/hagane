package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/clientip"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/tracing"
)

// The OCI registry (docs/design/registry.md), in serve or alone.

func httpURL(name string) (*url.URL, error) {
	v := os.Getenv(name)
	if v == "" {
		return nil, nil
	}
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%s: %q isn't an http(s) URL", name, v)
	}
	return u, nil
}

func registryIssuer(ctx context.Context, seal secrets.Sealer, pool *pgxpool.Pool) (*issuer.Issuer, error) {
	is := issuer.New(pool, issuer.Options{URL: server.RegistryIssuer, Keys: registryKeys(seal, pool), Trail: true})
	return is, is.Init(ctx)
}

// packageProxyOptions are the dependency proxy's for npm, PyPI and Maven,
// from the environment: the same egress rules and quota as the image
// proxy's, and the public registries' addresses.
func packageProxyOptions() (o server.PackageProxyOptions, err error) {
	allow, err := cidrsFrom("HAGANE_UPSTREAM_ALLOW")
	if err != nil {
		return o, err
	}
	o.HTTP = egress.ClientAllowing(allow, 0) // a file may be large; each request has its own deadline
	if v := os.Getenv("HAGANE_PROXY_QUOTA"); v != "" {
		if o.Quota, err = strconv.ParseInt(v, 10, 64); err != nil || o.Quota <= 0 {
			return o, fmt.Errorf("HAGANE_PROXY_QUOTA %q isn't a number of bytes", v)
		}
	}
	if o.NpmJS, err = httpURL("HAGANE_PROXY_NPMJS"); err != nil {
		return o, err
	}
	if o.PyPI, err = httpURL("HAGANE_PROXY_PYPI"); err != nil {
		return o, err
	}
	if o.MavenCentral, err = httpURL("HAGANE_PROXY_MAVEN_CENTRAL"); err != nil {
		return o, err
	}
	return o, nil
}

// registryOptions are the registry's, from the environment; the zero
// options, for none, without HAGANE_REGISTRY_STORAGE_URL.
func registryOptions(ctx context.Context, seal secrets.Sealer, pool *pgxpool.Pool) (o server.RegistryOptions, err error) {
	if o.Storage, err = httpURL("HAGANE_REGISTRY_STORAGE_URL"); err != nil || o.Storage == nil {
		return o, err
	}
	if o.URL, err = httpURL("HAGANE_REGISTRY_URL"); err != nil {
		return o, err
	}
	if o.URL != nil && o.URL.Path != "" && o.URL.Path != "/" {
		return o, errors.New("HAGANE_REGISTRY_URL can't have a path: clients look for /v2/ at the host's root")
	}
	if v := os.Getenv("HAGANE_PACKAGE_QUOTA"); v != "" {
		if o.Quota, err = strconv.ParseInt(v, 10, 64); err != nil || o.Quota <= 0 {
			return o, fmt.Errorf("HAGANE_PACKAGE_QUOTA %q isn't a number of bytes", v)
		}
	}
	if o.Keys, err = registryIssuer(ctx, seal, pool); err != nil {
		return o, err
	}
	// The dependency proxy reaches upstreams as importers reach forges:
	// public addresses, and the private ranges HAGANE_UPSTREAM_ALLOW names.
	allow, err := cidrsFrom("HAGANE_UPSTREAM_ALLOW")
	if err != nil {
		return o, err
	}
	o.Proxy.HTTP = egress.ClientAllowing(allow, 0) // a blob may be large; each request has its own deadline
	if v := os.Getenv("HAGANE_PROXY_QUOTA"); v != "" {
		if o.Proxy.Quota, err = strconv.ParseInt(v, 10, 64); err != nil || o.Proxy.Quota <= 0 {
			return o, fmt.Errorf("HAGANE_PROXY_QUOTA %q isn't a number of bytes", v)
		}
	}
	if o.Proxy.DockerHub, err = httpURL("HAGANE_PROXY_DOCKER_HUB"); err != nil {
		return o, err
	}
	// distribution's own storage, for collecting while it runs (R4).
	switch u := os.Getenv("HAGANE_REGISTRY_BUCKET_URL"); {
	case strings.HasPrefix(u, "s3://"):
		if o.Bucket, err = blobstore.NewS3(ctx, blobstore.S3Options{URL: u, Endpoint: os.Getenv("HAGANE_REGISTRY_BUCKET_S3_ENDPOINT"),
			PathStyle: os.Getenv("HAGANE_REGISTRY_BUCKET_S3_PATH_STYLE") == "1"}); err != nil {
			return o, err
		}
	case strings.HasPrefix(u, "file://"):
		if o.Bucket, err = blobstore.NewDir(strings.TrimPrefix(u, "file://")); err != nil {
			return o, err
		}
	case u != "":
		return o, fmt.Errorf("HAGANE_REGISTRY_BUCKET_URL %q is neither s3:// nor file://", u)
	}
	bucket := "none: distribution's garbage-collect frees bytes"
	if o.Bucket != nil {
		bucket = o.Bucket.Name()
	}
	slog.Info("registry", "storage", o.Storage.Redacted(), "keys", o.Keys.Backend(), "bucket", bucket)
	return o, nil
}

// withRegistry is next, but for /v2/.
func withRegistry(srv *server.Server, next http.Handler) http.Handler {
	door := srv.Registry()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if srv.ServesRegistry(r) {
			door.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func openStore(ctx context.Context) (*pgxpool.Pool, error) {
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return nil, err
	}
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return pool, nil
}

// registryJWKS prints the storage registry's jwks file.
func registryJWKS(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("registry-jwks", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	out := fs.String("out", "", "write the JWKS here instead of stdout (/dev/termination-log, for forge-operator)")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return errors.New("usage: hagane registry-jwks [--out <file>]")
	}
	pool, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	seal, err := secrets.FromEnv()
	if err != nil {
		return err
	}
	is, err := registryIssuer(ctx, seal, pool)
	if err != nil {
		return err
	}
	set, err := is.JWKS(ctx)
	if err != nil {
		return err
	}
	if *out == "" {
		return json.NewEncoder(os.Stdout).Encode(set)
	}
	b, err := json.Marshal(set)
	if err != nil {
		return err
	}
	// Public keys only: readable by anyone is fine.
	return os.WriteFile(*out, append(b, '\n'), 0o644) // #nosec G306 -- public keys only: readable by anyone is fine
}

// registryForget forgets the layers no image has.
func registryForget(ctx context.Context) error {
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	_, window, err := backupConfig()
	if err != nil {
		return err
	}
	// Layers are forgotten a day after no image has them, and that day
	// counts from the end of the restore window, so a database restored to
	// before their image's deletion still finds them in Storage.
	n, err := db.New(pool).PackageForgetBlobs(ctx, time.Now().Add(-window))
	if err != nil {
		return err
	}
	slog.Info("forgot the layers no image has", "layers", n)
	return nil
}

// registryCmd serves the registry alone.
func registryCmd(ctx context.Context) error {
	stopTracing, err := tracing.Setup(ctx)
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = stopTracing(sctx)
	}()
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return err
	}
	maint, err := maintenanceWatcher()
	if err != nil {
		return err
	}
	pool, err := store.OpenGated(ctx, dsn, maint)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return err
	}
	startMaintenance(ctx, maint, pool)
	stopProcess, err := startProcess(ctx, pool, "registry")
	if err != nil {
		return err
	}
	defer stopProcess()
	metrics.Pool(pool, "hagane")
	if err := serveMetrics(ctx, pool); err != nil {
		return err
	}
	seal, err := serveSecrets(ctx)
	if err != nil {
		return err
	}
	o, err := registryOptions(ctx, seal, pool)
	if err != nil {
		return err
	}
	if o.Storage == nil {
		return errors.New("HAGANE_REGISTRY_STORAGE_URL must be set")
	}
	addr := listenAddr()
	base := baseURL(addr)
	is := issuer.New(pool, issuer.Options{URL: base, Keys: issuerKeys(seal, pool)})
	if err := is.Init(ctx); err != nil {
		return err
	}
	aud := os.Getenv("HAGANE_SPIFFE_AUDIENCE")
	if aud == "" {
		aud = base
	}
	sv := spiffe.New(pool, spiffe.Options{Audience: aud,
		HTTP: egress.Client(os.Getenv("HAGANE_SPIFFE_ALLOW_PRIVATE") == "1", 15*time.Second)})
	go refreshBundles(ctx, sv)
	valkeyState, results, closeValkey, err := openValkey(ctx)
	if err != nil {
		return err
	}
	defer closeValkey()
	limiter, err := rateLimits(valkeyState)
	if err != nil {
		return err
	}
	attestKeys, err := attestKeyring(ctx, seal, pool)
	if err != nil {
		return err
	}
	srv := server.NewServer(&store.Store{Pool: pool}, nil, server.Options{Issuer: is, SPIFFE: sv, Secrets: seal, BaseURL: base, Registry: o, Attest: attestKeys,
		Limiter: limiter, Results: results, Maintenance: maint})
	go srv.RunAttestations(ctx, time.Minute)
	mux := http.NewServeMux()
	mux.Handle(server.RegistryTokenPath, srv.RegistryToken())
	mux.Handle(server.AttestationKeysPath, srv.AttestationKeys())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if err := pool.Ping(r.Context()); err != nil {
			http.Error(w, "no database", http.StatusServiceUnavailable)
		}
	})
	proxies, err := clientip.Parse(os.Getenv("HAGANE_TRUSTED_PROXIES"))
	if err != nil {
		return err
	}
	return listen(ctx, addr, metrics.HTTP(proxies.Middleware(srv.MaintenanceHeader(srv.RateLimit(withRegistry(srv, mux))))))
}

// listen serves h on addr until ctx ends, and then lets requests finish.
func listen(ctx context.Context, addr string, h http.Handler) error {
	hs := &http.Server{Addr: addr, Handler: h, ReadHeaderTimeout: 5 * time.Second}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	slog.Info("listening", "addr", addr)
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	return nil
}

// registryWindow opens, closes or shows the collection window
// (docs/guides/registry.md): while it's open every replica's door refuses
// pushes, within a few seconds, so distribution's garbage-collect can run.
func registryWindow(ctx context.Context, args []string) error {
	pool, err := openStore(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	q, now := db.New(pool), time.Now()
	usage := errors.New("usage: hagane registry-window open [duration] | close | status")
	if len(args) == 0 {
		return usage
	}
	who := "operator"
	if u := os.Getenv("USER"); u != "" {
		who = u
	}
	switch args[0] {
	case "status":
		until, err := q.RegistryWindow(ctx, now)
		if err != nil {
			return err
		}
		if !until.After(time.Unix(0, 0)) {
			fmt.Println("closed")
			return nil
		}
		fmt.Println("open until", until.UTC().Format(time.RFC3339))
		return nil
	case "open":
		d := 2 * time.Hour
		if len(args) > 1 {
			if d, err = time.ParseDuration(args[1]); err != nil || d <= 0 || d > 24*time.Hour {
				return fmt.Errorf("a duration up to 24h, such as 90m: %q", args[1])
			}
		}
		until := now.Add(d)
		if _, err := server.SetCollectionWindow(ctx, q, until, who, now); err != nil {
			return err
		}
		slog.Info("the collection window is open: pushes are refused, within 5 seconds on every replica; run distribution's garbage-collect, then close it",
			"until", until.UTC().Format(time.RFC3339))
		return nil
	case "close":
		was, err := server.SetCollectionWindow(ctx, q, time.Time{}, who, now)
		if err != nil {
			return err
		}
		if was.IsZero() {
			slog.Info("the collection window was not open")
		} else {
			slog.Info("the collection window is closed")
		}
		return nil
	}
	return usage
}

// packageQuotaFromEnv is HAGANE_PACKAGE_QUOTA, a repo's packages' bytes,
// images and the others together; 0 for the default.
func packageQuotaFromEnv() (int64, error) {
	v := os.Getenv("HAGANE_PACKAGE_QUOTA")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("HAGANE_PACKAGE_QUOTA %q isn't a number of bytes", v)
	}
	return n, nil
}

// mavenSnapshotBuildsFromEnv is HAGANE_MAVEN_SNAPSHOT_BUILDS, how many
// builds of a Maven SNAPSHOT are kept; 0 for the default.
func mavenSnapshotBuildsFromEnv() (int, error) {
	v := os.Getenv("HAGANE_MAVEN_SNAPSHOT_BUILDS")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("HAGANE_MAVEN_SNAPSHOT_BUILDS %q isn't a number of builds", v)
	}
	return n, nil
}
