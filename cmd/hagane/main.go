// Command hagane is the Hagane forge server.
//
//	hagane migrate   apply migrations and sync the built-in roles, as the schema owner
//	hagane setup-roles --app-password-file FILE [--graph-login ROLE=USER:FILE ...]
//	                 give hagane_app, and graph logins, their passwords from
//	                 files, after migrate (an installer's step; see setup_roles.go)
//	hagane serve     serve the API (/api/v1, /api/ui), OIDC sign-in (/login, /logout),
//	                 SCIM provisioning (/scim/v2), the MCP gateway (/mcp) and the
//	                 web UI (everything else, from the embedded web/dist), and
//	                 gitdb's AuthzProvider when HAGANE_AUTHZ_LISTEN is set
//	hagane registry  serve the OCI registry (/v2/ and its tokens) alone, so
//	                 that image pushes scale apart from the API; serve
//	                 serves it too
//	hagane registry-forget
//	                 forget the layers no image has, as the schema owner,
//	                 before distribution's garbage-collect takes their bytes
//	hagane registry-window open [duration] | close | status
//	                 open the collection window (2h by default, 24h at
//	                 most): pushes are refused with 503 while
//	                 distribution's garbage-collect runs; pulls go on
//	hagane registry-jwks [--out <file>]
//	                 print the keys the storage registry is to trust, for its
//	                 auth.token.jwks file (docs/guides/registry.md), or write
//	                 them to <file>: /dev/termination-log for forge-operator
//	hagane rotate-signing-key [actions|registry|ssf] [--retire-all]
//	                 sign new tokens with a new key (the Actions issuer's,
//	                 with actions); the previous key stays published, and
//	                 the one before it is retired (so rotate no more often
//	                 than tokens live, 8h at most). With registry, the new
//	                 key signs only after the next rotation: give the storage
//	                 registry the new registry-jwks, and restart it, between
//	                 the two. --retire-all retires every other key at once,
//	                 as a restore does: every token signed before stops
//	                 verifying. With ssf, both the ES256 and the ES384 keys
//	                 rotate
//	hagane sync-gitdb-users
//	                 create Hagane's users and bots in gitdb and link them to
//	                 Hagane's issuer (HAGANE_BASE_URL), as the schema owner
//	hagane backup status
//	                 each database's WAL archive and the cuts inside the
//	                 backup window (docs/design/backup-restore.md); fails
//	                 unless every database can be restored
//	hagane audit verify <dir>
//	hagane audit shred --enterprise <slug> --subject <login> --reason <why>
//	                 checks the audit log of an org export unpacked in dir,
//	                 without Hagane (docs/reference/export-format.md)
//	hagane restore save-tail --cut <name> [--out <file>]
//	                 before a restore, while the damaged databases can still
//	                 be read: keep their audit records, signals and counters
//	                 from the cut on, in <file> and the anchor bucket
//	hagane restore reconcile --cut <name> [--tail <file>] [--dry-run]
//	                 after the databases are back at the cut, before anything
//	                 serves: settle gitdb, blobs, the graph, search and Valkey
//	                 with them (docs/guides/backup-restore.md)
//	hagane idp add <slug> --enterprise <slug> (--entra-tenant <id> | --issuer <url>) --client-id <id>
//	                 add an OIDC identity provider, as the schema owner;
//	                 --entra-tenant pins an Entra ID provider to its tenant
//	hagane idp secret <slug> --client-secret-file <file>
//	                 set a provider's client secret, as the schema owner
//	                 (the API can't hold secrets until they move to KMS)
//	hagane idp set <slug> [--client-id <id>] [--name <name>] [--auto-provision=true|false] [--disabled=true|false]
//	                 change a provider, as the schema owner; its kind, issuer
//	                 and subject claim stay, as in the API, and a provider is
//	                 disabled, never deleted (its identities are kept)
//	hagane enterprise create <slug> [--name <name>]
//	                 make an enterprise, as the schema owner: a new install's
//	                 first step; again for one that exists changes nothing
//	hagane enterprise-owner <enterprise> <login> [-remove]
//	hagane passkeys reset <enterprise> <login>
//	                 remove all of a person's passkeys, as the schema owner,
//	                 for the only owner who lost theirs; they're told
//	hagane local-account invite <enterprise> <login> [--owner] [--out FILE]
//	                 invite someone to a local account, as the schema owner:
//	                 a one-time link, valid 7 days, with which they sign in
//	                 to Hagane itself with a passkey, for an install without
//	                 an identity provider; --owner makes them an owner of the
//	                 enterprise (an install's first), and --out writes the
//	                 link to FILE rather than printing it
//	hagane local-account reset <enterprise> <login> [--out FILE]
//	                 a new invitation for a local account, as the schema
//	                 owner, for the last owner who lost their passkeys: using
//	                 it replaces them and ends the account's sessions; the
//	                 person and the other owners are told
//	hagane ip-allowlist disable <enterprise> [<org>]
//	                 make a user an owner of its enterprise (who manages the
//	                 enterprise's custom roles), or no longer one, as the
//	                 schema owner
//	hagane kms status
//	                 every enterprise with its own key, and whether Hagane
//	                 can use it, as the schema owner
//	hagane scim-token <idp> [--holder <name>] [--out <file>]
//	hagane operator-token <enterprise> [--out <file>]
//	                 mint the identity provider's SCIM token, as the schema
//	                 owner; its earlier tokens work for a day more
//
// Configuration is by environment:
//
//	HAGANE_DATABASE_URL          the server's DSN, as hagane_app
//	HAGANE_MIGRATE_DATABASE_URL  the schema owner's DSN, for migrate and -fixture
//	HAGANE_SIGNALS_DATABASE_URL  the security signals' database, as hagane_app
//	                             (docs/design/security-signals.md); default
//	                             hagane_signals beside HAGANE_DATABASE_URL's
//	HAGANE_SIGNALS_MIGRATE_DATABASE_URL
//	                             the signals database as its owner, for
//	                             migrate; default hagane_signals beside
//	                             HAGANE_MIGRATE_DATABASE_URL's, made if missing
//	HAGANE_SIGNALS               off records no signals
//	HAGANE_GRAPH_DATABASE_URL    the code graph's database, as codeboard_app
//	                             (docs/design/s5-graph.md); unset serves no
//	                             graphs, except the fake gitdb's sample
//	HAGANE_GRAPH_MIGRATE_DATABASE_URL
//	                             the code graph's DSN as its schema owner, for
//	                             migrate; unset leaves that database alone
//	HAGANE_GRAPH_ANALYTICS_DATABASE_URL
//	                             the code graph's DSN as codeboard_graph, to
//	                             compute hub scores and communities; unset,
//	                             reports say their analytics are pending
//	HAGANE_GRAPH_WORKER_DATABASE_URL
//	                             the code graph's DSN as codeboard_worker, to
//	                             embed symbols with HAGANE_OLLAMA_URL's model
//	                             (or HAGANE_ONNX_MODEL_DIR's)
//	HAGANE_GRAPH_REFERENCE_DATABASE_URL
//	                             the code graph's DSN as codeboard_reference, to
//	                             fetch the public packages repos use (Go, Cargo,
//	                             npm, PyPI, Maven, NuGet) into the dependency
//	                             graphs, with their advisories (referenceWorker)
//	HAGANE_GRAPH_BUILDERS        graphs built at once from pushed branches
//	                             (default 1; 0 builds none, as for a second
//	                             process sharing the database)
//	HAGANE_GRAPH_ANALYSIS        off stops builds running Codeboard's analysers
//	                             (Go vet, the security, source and graph rules)
//	                             and storing their findings; default on
//	OTEL_EXPORTER_OTLP_ENDPOINT  where to send traces over OTLP/HTTP (or
//	                             OTEL_EXPORTER_OTLP_TRACES_ENDPOINT; with the
//	                             other standard OTEL_ variables); unset, spans
//	                             go nowhere (internal/tracing)
//	HAGANE_TRACE_WORKERS         1 traces each run of a background worker
//	                             (webhooks, Actions, mail...) as its own
//	                             trace; default off, since most runs are idle
//	HAGANE_VALKEY_URL            Valkey, standalone or a cluster, for state every
//	                             Hagane process shares: valkey://host:6379, or
//	                             valkeys:// for TLS, with ?addr=host:port for
//	                             more of a cluster's nodes; HAGANE_VALKEY_CA_FILE,
//	                             _CERT_FILE, _KEY_FILE and _PASSWORD_FILE
//	                             (internal/cache). Unset, there's none
//	HAGANE_VALKEY_CACHE_URL      another Valkey for the results cache alone,
//	                             which may evict (docs/design/caching.md),
//	                             with HAGANE_VALKEY_CACHE_CA_FILE and the rest
//	                             as above; unset, the cache shares
//	                             HAGANE_VALKEY_URL, which must then be sized
//	                             not to evict (evicting a rate-limit bucket
//	                             refills it). With neither, nothing is cached
//	HAGANE_CACHE_MAX_VALUE       the largest value the results cache stores,
//	                             in bytes (default 5 MiB)
//	HAGANE_AUTH_CACHE            off to look every credential and repo up in
//	                             Postgres; on by default, kept in this
//	                             process for up to 30 seconds and dropped by
//	                             NOTIFY hagane_auth on any change
//	HAGANE_RATE_LIMITS           off for no per-principal rate limits; on by
//	                             default, shared in Valkey or, without it, per
//	                             process (internal/ratelimit)
//	HAGANE_METRICS_LISTEN        the operations listener, such as :9090:
//	                             Prometheus /metrics, /healthz and /readyz
//	                             (and /readyz?write=1, not ready in
//	                             maintenance), never behind the ingress;
//	                             unset, none (internal/metrics)
//	HAGANE_READ_ONLY             on to serve read-only whatever the
//	                             maintenance row says, as against a standby or
//	                             a database being upgraded
//	                             (docs/guides/maintenance.md)
//	HAGANE_OPERATOR              who `hagane maintenance` records as having
//	                             run it; the OS user by default
//	HAGANE_ONNX_MODEL_DIR        instead of Ollama, embed in process with the
//	                             ONNX model there (model.onnx, vocab.txt), in
//	                             a binary built with make build-onnx; see
//	                             cmd/hagane/embeddings.go for the HAGANE_ONNX_
//	                             settings
//	HAGANE_OLLAMA_URL            an Ollama for semantic code search's query
//	                             embeddings; unset, searchGraphSemantic is 503
//	HAGANE_EMBEDDING_MODEL       the model the graph's symbols were embedded
//	                             with (default nomic-embed-text)
//	HAGANE_SEARCH_DIR            where to keep this process's part of the issue
//	                             index (docs/design/search.md, P5); unset,
//	                             Postgres answers issue searches
//	HAGANE_SEARCH_LISTEN         where the other search nodes reach it (default
//	                             127.0.0.1:0: a single node, or one machine's)
//	HAGANE_SEARCH_ADVERTISE      the host:port they dial (default the address
//	                             it listens on)
//	HAGANE_SEARCH_NODE           the node's name, its own and the same after a
//	                             restart (default the host's)
//	HAGANE_SEARCH_TLS_CA, _CERT, _KEY
//	                             PEM files for mutual TLS between the nodes,
//	                             required beyond loopback; the CA must sign
//	                             nothing else
//	HAGANE_SEARCH_SHARDS, HAGANE_SEARCH_REPLICAS
//	                             the index's shape when it's first made
//	                             (default 16 and 2)
//	HAGANE_EMBEDDING_QUERY_TIMEOUT
//	                             how long a semantic search waits for its
//	                             query's embedding (default 2s; an Ollama on
//	                             a CPU may need more)
//	HAGANE_ADDR                  listen address (default 127.0.0.1:8080)
//	HAGANE_BASE_URL              Hagane's external URL: OIDC callbacks, and the
//	                             issuer gitdb trusts (default http://HAGANE_ADDR)
//	HAGANE_GITDB_ADDR            gitdb's public gRPC address; unset runs on the
//	                             in-memory fake gitdb, for development
//	HAGANE_GITDB_TOKEN           the forge service account's gitdb credential
//	HAGANE_GITDB_INSECURE        "1" dials gRPC without TLS
//	HAGANE_GITDB_CA_FILE         a PEM bundle gitdb's router certificate
//	                             chains to (gRPC and smart HTTP), in place of
//	                             the system roots
//	HAGANE_GITDB_FORGE_ID        the forge service account's gitdb principal id
//	HAGANE_GITEA_HOST            a second host name (with its port, if it has
//	                             one) whose root serves the part of Gitea's API
//	                             that tools use, for those that can't be given a
//	                             path (Flux). It's always at /compat/gitea.
//	HAGANE_GITDB_GIT_URL         gitdb's smart-HTTP router: Hagane serves git at
//	                             /{owner}/{repo}.git by proxy, where Actions jobs'
//	                             tokens work; unset serves no git
//	HAGANE_GIT_SSH_URL           gitdb's SSH door as people reach it,
//	                             ssh://git@host[:port]: repos' ssh_url, for users'
//	                             SSH keys and deploy keys; unset shows none
//	HAGANE_AUTHZ_LISTEN          the AuthzProvider's address: unix:///path, or
//	                             host:port with HAGANE_AUTHZ_TLS_CERT and _KEY
//	                             (gitdb refuses plaintext except on a socket);
//	                             gitdb's policy hook is served there too
//	HAGANE_ISSUER_LISTEN         host:port serving only the issuer's discovery
//	                             document and JWKS, over TLS 1.3: where gitdb's
//	                             routers fetch Hagane's keys in-cluster (their
//	                             issuer's jwks_url); the certificate is
//	                             HAGANE_ISSUER_TLS_CERT and _KEY, or else the
//	                             AuthzProvider's
//	HAGANE_AUDIT_ANCHOR_BUCKET   s3://bucket/prefix: where each enterprise's audit
//	                             chain head is anchored, hourly, under Object
//	                             Lock (the bucket must have it on); unset
//	                             anchors nothing, so retention removes nothing.
//	                             AWS_* configure the client; with it:
//	HAGANE_AUDIT_S3_ENDPOINT     an S3-compatible endpoint, such as MinIO's
//	HAGANE_AUDIT_S3_PATH_STYLE   "1" addresses the bucket in the path
//	HAGANE_AUDIT_ANCHOR_RETAIN_DAYS
//	                             how long anchors are locked (default 2557)
//	HAGANE_AUDIT_LAKE_HOSTED     s3://bucket/prefix: Hagane's own bucket for
//	                             hosted audit tables (an export's mode hosted),
//	                             each enterprise's under its id; its Iceberg
//	                             REST catalog at /iceberg serves them. Unset
//	                             refuses hosted mode. With it:
//	HAGANE_AUDIT_LAKE_HOSTED_REGION, _ENDPOINT, _PATH_STYLE ("1")
//	                             the bucket's S3 client; _PUBLIC_ENDPOINT the
//	                             endpoint readers reach it by, if not _ENDPOINT
//	HAGANE_AUDIT_LAKE_HOSTED_ACCESS_KEY, _SECRET_KEY
//	                             the bucket's keys; unset uses AWS's default
//	                             chain (AWS_*, a web identity, the instance's
//	                             role)
//	HAGANE_AUDIT_LAKE_HOSTED_KMS_KEY
//	                             the AWS KMS key each object is written under
//	HAGANE_AUDIT_LAKE_HOSTED_READER_ROLE, _STS_ENDPOINT
//	                             the role readers' credentials assume, scoped
//	                             by a session policy to the enterprise's
//	                             prefix, read-only, for an hour; unset vends
//	                             none
//	HAGANE_BACKUP_CUT_INTERVAL   how often a cut names one restore point in every
//	                             database, Hagane's, the signals', the graph's
//	                             and gitdb's (default 1h; off for none); its
//	                             manifest goes to the anchor bucket too
//	                             (docs/design/backup-restore.md)
//	HAGANE_BACKUP_BASE_HAGANE    where a database's base backups are listed, so a
//	HAGANE_BACKUP_BASE_SIGNALS   cut is restorable only with one before it:
//	HAGANE_BACKUP_BASE_GRAPH     wal-g:<loc>, pgbackrest:<loc>#<stanza>, or
//	HAGANE_BACKUP_BASE_GITDB     archive:<loc> (a WAL archive of plain files);
//	                             <loc> is s3://bucket/prefix or file:///path.
//	                             Unset: that database's are unchecked
//	HAGANE_BACKUP_S3_ENDPOINT, HAGANE_BACKUP_S3_PATH_STYLE, HAGANE_BACKUP_S3_REGION
//	                             for s3:// catalogs; AWS_* the credentials
//	HAGANE_BACKUP_WINDOW         how far back restores reach (default 14d): cuts
//	                             are kept this long, and deleted blobs too, so
//	                             a restored database finds what it names
//	HAGANE_AUDIT_STREAM_ALLOW_PRIVATE
//	                             "1" lets audit streams reach private and
//	                             loopback addresses (otherwise refused)
//	HAGANE_TRUSTED_PROXIES       comma-separated proxies (CIDRs or addresses)
//	                             whose X-Forwarded-For names the client, for
//	                             sign-in and audit source addresses (none:
//	                             the peer is the client)
//	HAGANE_SPIFFE_AUDIENCE       the aud bots' JWT-SVIDs must name (default
//	                             HAGANE_BASE_URL)
//	HAGANE_SPIFFE_ALLOW_PRIVATE  "1" lets SPIFFE bundle endpoints be private or
//	                             loopback addresses (otherwise refused)
//	HAGANE_SPIFFE_PRIVATE_HOSTS  comma-separated host names whose SPIFFE bundle
//	                             endpoints may be private, such as SPIRE's
//	                             OIDC discovery provider in the same cluster;
//	                             other hosts stay public only
//	HAGANE_WAG_ALLOW_PRIVATE     "1" lets agent platforms' issuers (workload
//	                             authorization grants) be private or loopback
//	                             addresses (otherwise refused)
//	HAGANE_BLOB_URL              where attachments, release files and Actions artifacts are
//	                             kept: s3://bucket/
//	                             prefix (AWS_* configure the client), or
//	                             file:///an/absolute/directory; unset keeps none,
//	                             so nobody can upload any. With S3:
//	HAGANE_BLOB_S3_ENDPOINT      an S3-compatible endpoint, such as MinIO's
//	HAGANE_BLOB_S3_PUBLIC_ENDPOINT  the endpoint clients reach the bucket by, when
//	                             it isn't Hagane's own; for Git LFS
//	HAGANE_BLOB_S3_PATH_STYLE    "1" addresses the bucket in the path
//	HAGANE_ATTACHMENT_QUOTA      a repo's attachment bytes (default 1 GiB)
//	HAGANE_EXPORT_DIR            where org exports' parts are written before they
//	                             go to the blob store (default the system's temporary
//	                             directory): room for a part, about 4 GiB, and its
//	                             largest file
//	HAGANE_CHAT_ATTACHMENT_QUOTA an org's channels' attachment bytes
//	                             (default 10 GiB)
//	HAGANE_RELEASE_QUOTA         a repo's release files' bytes (default 20 GiB)
//	HAGANE_LFS_QUOTA             bytes of Git LFS files uploaded to a repo (default 50 GiB)
//	HAGANE_ORG_STORAGE_QUOTA     the bytes an org may store, everything
//	                             together, unless its enterprise or the org
//	                             has a limit of its own; unset or 0, none
//	                             (docs/design/org-quotas-and-health.md)
//	HAGANE_LFS_MAX_OBJECT        a Git LFS file's bytes (default 10 GiB)
//	HAGANE_LFS_DIRECT            "on" sends git-lfs to the S3 bucket itself, "off"
//	                             has every file go through Hagane; default on,
//	                             but off with HAGANE_BLOB_S3_ENDPOINT and no
//	                             HAGANE_BLOB_S3_PUBLIC_ENDPOINT, as clients may
//	                             not reach it; off for an enterprise with its
//	                             own key, whatever this says
//	HAGANE_KMS_AWS_ENDPOINT      an endpoint for AWS KMS and STS other than
//	                             AWS's, such as LocalStack, for enterprises'
//	                             own keys (docs/design/customer-kms.md); the
//	                             clouds' credentials are their SDKs' usual
//	HAGANE_REGISTRY_STORAGE_URL  the private registry (CNCF distribution 3.1.5 or
//	                             later) that keeps packages' bytes; unset serves
//	                             no registry (docs/guides/registry.md). With it:
//	HAGANE_REGISTRY_URL          where clients find the registry, when it has a
//	                             host of its own (default HAGANE_BASE_URL)
//	HAGANE_PACKAGE_QUOTA         a repo's package bytes, images, npm's, PyPI's and Maven's together (default 50 GiB)
//	HAGANE_MAVEN_SNAPSHOT_BUILDS the builds of a Maven SNAPSHOT kept (default 10)
//	HAGANE_PROXY_QUOTA           an org's dependency proxy cache bytes
//	                             (default 50 GiB; docs/design/dependency-proxy.md)
//	HAGANE_UPSTREAM_ALLOW        comma-separated private ranges (CIDRs) the
//	                             dependency proxy's upstreams may be in
//	HAGANE_PROXY_DOCKER_HUB      where docker.io is pulled from (default
//	                             https://registry-1.docker.io), such as a mirror
//	HAGANE_PROXY_NPMJS           where npmjs.org is fetched from (default
//	                             https://registry.npmjs.org); likewise
//	HAGANE_PROXY_PYPI            pypi.org's index (default https://pypi.org) and
//	HAGANE_PROXY_MAVEN_CENTRAL   maven-central (default
//	                             https://repo.maven.apache.org/maven2). The
//	                             proxy quota, the allowed ranges and these
//	                             need no registry: npm, PyPI and Maven
//	                             upstreams need only HAGANE_BLOB_URL.
//	HAGANE_SMTP_URL              the mail server notifications are mailed through:
//	                             smtp://user:password@host:587 (STARTTLS),
//	                             smtps://user:password@host:465, or
//	                             smtp://host:25?tls=off for a local relay; unset
//	                             mails nothing. With it:
//	HAGANE_EMAIL_FROM            who the mail is from, such as
//	                             Hagane <hagane@example.com>
//	HAGANE_ACTIONS_ARTIFACT_QUOTA
//	                             an org's artifact bytes (default 10 GiB)
//	HAGANE_ACTIONS_CACHE_QUOTA   a repo's Actions cache bytes (default 10 GiB);
//	                             the cache keeps its entries in the blob store
//	HAGANE_SLACK_CLIENT_ID       this server's Slack app (D12), registered at
//	HAGANE_SLACK_CLIENT_SECRET   api.slack.com with the redirect URL
//	HAGANE_SLACK_SIGNING_SECRET  <base>/settings/slack/installed, events at
//	                             <base>/integrations/slack/events (link_shared,
//	                             for the base's domain), and the /hagane
//	                             command at <base>/integrations/slack/commands
//	HAGANE_IMPORT_SECRETS        how gitdb is lent the credential of each fetch
//	                             when importing from another forge: bao
//	                             (OpenBao's KV v2 at HAGANE_BAO_ADDR; the
//	                             token also needs create and update on data/,
//	                             and delete on metadata/, of the prefix below),
//	                             or file:<dir> that gitdb reads too, for
//	                             development; unset imports nothing. With it:
//	HAGANE_IMPORT_SECRET_PREFIX  gitdb's mirror_secret_prefix, such as
//	                             kv/gitdb-mirrors
//	HAGANE_IMPORT_ALLOW          comma-separated private ranges (CIDRs) that
//	                             forges to import from may be in; gitdb's
//	                             mirror_allow must have them too
//	HAGANE_IMPORT_WORKERS        repos imported at once (default 2; 0 for a
//	                             process that shouldn't)
//	HAGANE_GITDB_POLICY_HOOK     "1" once gitdb's policy_hook_addr names that
//	                             address: rulesets' creation and update rules
//	                             are then decided by the hook, exactly; unset,
//	                             either refuses any git write to its refs
//
// `serve -fixture` also seeds the development fixture into an empty
// database (see internal/fixture for its tokens). Its repos exist only in
// the fake gitdb:
//
//	curl -H 'Authorization: Bearer tok-alice' localhost:8080/api/v1/repos/acme/widgets
//	claude mcp add --transport http hagane http://localhost:8080/mcp --header 'Authorization: Bearer tok-agent-bob'
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	authzv1 "github.com/hyperspike/gitdb/api/gen/gitdb/authz/v1"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/hyperspike/hagane/internal/actions"
	"github.com/hyperspike/hagane/internal/blobstore"
	"github.com/hyperspike/hagane/internal/cache"
	"github.com/hyperspike/hagane/internal/codeboard/codegraph"
	"github.com/hyperspike/hagane/internal/codeboard/embeddings"
	"github.com/hyperspike/hagane/internal/codeboard/findings"
	"github.com/hyperspike/hagane/internal/codeboard/jobs"
	graphdb "github.com/hyperspike/hagane/internal/codeboard/postgres"
	graphpg "github.com/hyperspike/hagane/internal/codeboard/postgres/db"
	"github.com/hyperspike/hagane/internal/codeboard/reference"
	"github.com/hyperspike/hagane/internal/codeboard/telemetry"
	"github.com/hyperspike/hagane/internal/graphsvc"
	"github.com/hyperspike/hagane/internal/metrics"
	"github.com/hyperspike/hagane/internal/ratelimit"
	"github.com/hyperspike/hagane/internal/restore"
	"github.com/hyperspike/hagane/internal/tracing"
	"github.com/hyperspike/hagane/internal/wake"
	"github.com/hyperspike/hagane/internal/window"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/hyperspike/hagane/internal/auditlake"
	"github.com/hyperspike/hagane/internal/auditlog"
	"github.com/hyperspike/hagane/internal/authz"
	"github.com/hyperspike/hagane/internal/backup"
	"github.com/hyperspike/hagane/internal/clientip"
	"github.com/hyperspike/hagane/internal/egress"
	"github.com/hyperspike/hagane/internal/export"
	"github.com/hyperspike/hagane/internal/fixture"
	"github.com/hyperspike/hagane/internal/gitdb"
	"github.com/hyperspike/hagane/internal/giteacompat"
	"github.com/hyperspike/hagane/internal/issuer"
	"github.com/hyperspike/hagane/internal/issuesem"
	"github.com/hyperspike/hagane/internal/kms"
	"github.com/hyperspike/hagane/internal/localpw"
	"github.com/hyperspike/hagane/internal/login"
	"github.com/hyperspike/hagane/internal/mail"
	"github.com/hyperspike/hagane/internal/maintenance"
	"github.com/hyperspike/hagane/internal/mcpgw"
	"github.com/hyperspike/hagane/internal/notices"
	"github.com/hyperspike/hagane/internal/purge"
	"github.com/hyperspike/hagane/internal/scim"
	"github.com/hyperspike/hagane/internal/search"
	"github.com/hyperspike/hagane/internal/searchidx"
	"github.com/hyperspike/hagane/internal/secrets"
	"github.com/hyperspike/hagane/internal/server"
	"github.com/hyperspike/hagane/internal/signals"
	"github.com/hyperspike/hagane/internal/slack"
	"github.com/hyperspike/hagane/internal/specmeta"
	"github.com/hyperspike/hagane/internal/spiffe"
	"github.com/hyperspike/hagane/internal/ssf"
	"github.com/hyperspike/hagane/internal/store"
	"github.com/hyperspike/hagane/internal/store/db"
	"github.com/hyperspike/hagane/internal/wag"
	"github.com/hyperspike/hagane/internal/webhook"
	"github.com/hyperspike/hagane/web"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: hagane notices | licence install <file> | licence status | support bundle | airgap check | migrate | setup-roles ... | serve [-fixture] | sync-gitdb-users | rotate-signing-key | scim-token <idp> [--holder <name>] [--out <file>] | operator-token <enterprise> | enterprise create <slug> | idp add <slug> ... | idp secret <slug> ... | idp set <slug> ... | secrets keygen <file> | kms status | maintenance on|off|status [--json] | upgrade check|plan | enterprise-owner <enterprise> <login> | passkeys reset <enterprise> <login> | local-account invite|reset <enterprise> <login> ... | ip-allowlist disable <enterprise> [<org>] | freezes list|thaw <enterprise> ... | graph create-login ... | graph add-model ...")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	var err error
	switch os.Args[1] {
	case "notices":
		fmt.Print(notices.Text)
		return
	case "licence":
		err = licenceCmd(ctx, os.Args[2:], os.Stdout)
	case "support":
		err = supportCmd(ctx, os.Args[2:])
	case "airgap":
		err = airgapCmd(ctx, os.Args[2:], os.Stdout)
	case "migrate":
		err = migrate(ctx)
	case "serve":
		err = serve(ctx, os.Args[2:])
	case "sync-gitdb-users":
		err = syncUsers(ctx)
	case "registry":
		err = registryCmd(ctx)
	case "registry-forget":
		err = registryForget(ctx)
	case "registry-window":
		err = registryWindow(ctx, os.Args[2:])
	case "registry-jwks":
		err = registryJWKS(ctx, os.Args[2:])
	case "attest-key":
		err = attestKeyCmd(ctx, os.Args[2:], os.Stdout)
	case "rotate-signing-key":
		err = rotateKey(ctx, os.Args[2:])
	case "scim-token":
		err = scimToken(ctx, os.Args[2:])
	case "operator-token":
		err = operatorToken(ctx, os.Args[2:])
	case "enterprise-owner":
		err = enterpriseOwner(ctx, os.Args[2:])
	case "enterprise":
		err = enterpriseCmd(ctx, os.Args[2:], os.Stdout)
	case "ip-allowlist":
		err = ipAllowlistCmd(ctx, os.Args[2:])
	case "passkeys":
		err = passkeysCmd(ctx, os.Args[2:])
	case "local-account":
		err = localAccountCmd(ctx, os.Args[2:], os.Stdout)
	case "secrets":
		err = secretsCmd(ctx, os.Args[2:])
	case "kms":
		err = kmsCmd(ctx, os.Args[2:])
	case "graph":
		err = graphCmd(ctx, os.Args[2:])
	case "setup-roles":
		err = setupRolesCmd(ctx, os.Args[2:], os.Stdout)
	case "backup":
		err = backupCmd(ctx, os.Args[2:])
	case "maintenance":
		err = maintenanceCmd(ctx, os.Args[2:])
	case "upgrade":
		err = upgradeCmd(ctx, os.Args[2:], os.Stdout)
	case "restore":
		err = restoreCmd(ctx, os.Args[2:])
	case "audit":
		err = auditCmd(ctx, os.Args[2:])
	case "freezes":
		err = freezesCmd(ctx, os.Args[2:], os.Stdout)
	case "idp":
		switch {
		case len(os.Args) >= 3 && os.Args[2] == "add":
			err = idpAdd(ctx, os.Args[3:])
		case len(os.Args) >= 3 && os.Args[2] == "secret":
			err = idpSecret(ctx, os.Args[3:])
		case len(os.Args) >= 3 && os.Args[2] == "set":
			err = idpSet(ctx, os.Args[3:], os.Stdout)
		default:
			err = errors.New("usage: hagane idp add <slug> ... | idp set <slug> ... | idp secret <slug> --client-secret-file <file>")
		}
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	var code exitError
	if errors.As(err, &code) {
		os.Exit(int(code)) // it has said why
	}
	if err != nil {
		slog.Error("hagane", "err", err)
		os.Exit(1)
	}
}

func env(name string) (string, error) {
	if v := os.Getenv(name); v != "" {
		return v, nil
	}
	return "", fmt.Errorf("%s is not set", name)
}

func migrate(ctx context.Context) error {
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	v, err := store.Migrate(ctx, dsn)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := store.SyncBuiltinRoles(ctx, pool, specmeta.Roles); err != nil {
		return err
	}
	if err := store.SyncScopes(ctx, pool, specmeta.Scopes); err != nil {
		return err
	}
	slog.Info("migrated", "version", v, "roles", len(specmeta.Roles))
	if err := migrateSignals(ctx); err != nil {
		return err
	}
	return migrateGraph(ctx)
}

// migrateGraph applies the code graph's migrations, when
// HAGANE_GRAPH_MIGRATE_DATABASE_URL names its database.
func migrateGraph(ctx context.Context) error {
	dsn := os.Getenv("HAGANE_GRAPH_MIGRATE_DATABASE_URL")
	if dsn == "" {
		return nil
	}
	pool, err := graphdb.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("graph database: %w", err)
	}
	defer pool.Close()
	if err := graphdb.Migrate(ctx, pool); err != nil {
		return fmt.Errorf("graph database: %w", err)
	}
	// The reference tier: the org of the dependency graphs, with no Hagane
	// org behind it (§1.3).
	if _, _, err := reference.InitTier(ctx, pool); err != nil {
		return fmt.Errorf("graph database: the reference tier: %w", err)
	}
	slog.Info("migrated the graph database")
	return nil
}

// openGraph serves the code graph from HAGANE_GRAPH_DATABASE_URL, which
// must be the web-facing role and migrated: nil, and no graphs, when it is
// unset. Its transactions read with the caller's grant; only the graph
// builder's carry a write grant, for the repo it builds. The graph's
// background workers start beside it (graphWorkers).
func openGraph(ctx context.Context, git server.Git, hagane *pgxpool.Pool, results *cache.Results) (server.Graph, server.IssueSemantic, func(), error) {
	dsn := os.Getenv("HAGANE_GRAPH_DATABASE_URL")
	if dsn == "" {
		return nil, nil, func() {}, nil
	}
	var analysis bool
	switch v := os.Getenv("HAGANE_GRAPH_ANALYSIS"); v {
	case "", "on":
		analysis = true
	case "off":
	default:
		return nil, nil, nil, fmt.Errorf("HAGANE_GRAPH_ANALYSIS is on or off, not %q", v)
	}
	// Row-level security keys every read to the transaction's principal,
	// so a statement outside one sees nothing rather than failing: the
	// guard logs any such statement, which the tests forbid.
	cb := graphMetrics()
	pool, err := graphdb.OpenWithTracer(ctx, dsn, telemetry.MultiTracer{&graphdb.TxGuard{Logger: slog.Default()}, telemetry.PGXTracer{Metrics: cb}})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("graph database: %w", err)
	}
	metrics.Pool(pool, graphdb.RoleApp)
	graphProbe = func(ctx context.Context) (string, error) { return "", pool.Ping(ctx) }
	if err := graphdb.CheckRuntimeRole(ctx, pool, graphdb.RoleApp); err != nil {
		pool.Close()
		return nil, nil, nil, fmt.Errorf("graph database: %w", err)
	}
	if err := graphdb.CheckSchema(ctx, pool); err != nil {
		pool.Close()
		return nil, nil, nil, fmt.Errorf("graph database: %w", err)
	}
	cg := codegraph.NewService(pool)
	cg.Observer = cb
	cb.Running("serve")
	var embedder embeddings.EmbeddingProvider
	if cg.Semantic, embedder, err = semantic(cb); err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	stop, err := graphWorkers(ctx, embedder, hagane)
	if err != nil {
		pool.Close()
		return nil, nil, nil, err
	}
	var issues server.IssueSemantic
	if cg.Semantic.Provider != nil {
		query, like := issueSimilarity()
		issues = &issuesem.Searcher{Pool: pool, Provider: cg.Semantic.Provider, MinSimilarity: query, MinLike: like}
	}
	svc := graphsvc.New(cg, findings.New(pool, cg), git)
	svc.Analysis = analysis
	svc.Results = results
	return svc, issues, func() { stop(); pool.Close() }, nil
}

// graphWorkers runs the code graph's background work, each part when its
// role's DSN is set (they were Codeboard's separate worker processes):
//
//   - HAGANE_GRAPH_ANALYTICS_DATABASE_URL, as codeboard_graph: degrees,
//     hub scores, communities and the stored report, after each build;
//   - HAGANE_GRAPH_WORKER_DATABASE_URL, as codeboard_worker, with
//     HAGANE_OLLAMA_URL: the symbols' embeddings for semantic search. The
//     model must be registered in the graph database (codeboard embeddings
//     add-model) before builds queue its jobs; graphs built before it was
//     are queued when the worker starts. The same worker embeds issues and
//     pull requests (from hagane, as a worker) for semantic issue search.
func graphWorkers(ctx context.Context, p embeddings.EmbeddingProvider, hagane *pgxpool.Pool) (func(), error) {
	ctx, cancel := context.WithCancel(ctx)
	var pools []*pgxpool.Pool
	stop := func() {
		cancel()
		for _, p := range pools {
			p.Close()
		}
	}
	open := func(key, role string) (*pgxpool.Pool, error) {
		pool, err := graphdb.OpenWithTracer(ctx, os.Getenv(key), telemetry.PGXTracer{Metrics: graphMetrics()})
		if err == nil {
			pools = append(pools, pool)
			metrics.Pool(pool, role)
			err = graphdb.CheckRuntimeRole(ctx, pool, role)
		}
		if err != nil {
			stop()
			return nil, fmt.Errorf("%s: %w", key, err)
		}
		return pool, nil
	}
	if os.Getenv("HAGANE_GRAPH_ANALYTICS_DATABASE_URL") != "" {
		pool, err := open("HAGANE_GRAPH_ANALYTICS_DATABASE_URL", graphdb.RoleGraph)
		if err != nil {
			return nil, err
		}
		m := codegraph.NewMaintainer(pool)
		m.Logger, m.MaintainAfter, m.MaintainRows = slog.Default(), 2*time.Minute, 20000
		m.Observe = metrics.Runner("graph_analytics")
		cb := graphMetrics()
		cb.Running("graph")
		cb.RegisterGraph(m.LastPass, func(ctx context.Context) (float64, float64, error) {
			st, err := graphpg.New(pool).CodeGraphsDueStats(ctx)
			return float64(st.Due), st.OldestSeconds, err
		})
		go func() {
			if err := m.Run(ctx, 5*time.Second); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("graph analytics stopped", "err", err)
			}
		}()
		slog.Info("graph analytics")
	}
	if os.Getenv("HAGANE_GRAPH_WORKER_DATABASE_URL") != "" {
		if p == nil {
			stop()
			return nil, errors.New("HAGANE_GRAPH_WORKER_DATABASE_URL embeds symbols, and needs HAGANE_OLLAMA_URL or HAGANE_ONNX_MODEL_DIR")
		}
		pool, err := open("HAGANE_GRAPH_WORKER_DATABASE_URL", graphdb.RoleWorker)
		if err != nil {
			return nil, err
		}
		ix, err := embeddings.NewCodeIndexer(ctx, pool, p)
		if err != nil {
			stop()
			return nil, fmt.Errorf("HAGANE_GRAPH_WORKER_DATABASE_URL: %w", err)
		}
		ix.Logger = slog.Default()
		// Graphs built before the model was registered have no job; a
		// graph that has one is skipped.
		n, err := ix.Backfill(ctx)
		if err != nil {
			stop()
			return nil, fmt.Errorf("HAGANE_GRAPH_WORKER_DATABASE_URL: %w", err)
		}
		// A job is 8 calls at most, so it ends inside its lease even when
		// each call takes the minute a CPU may: the lease isn't renewed.
		// The rest of a graph is a continuation job.
		ix.Budget = 256
		cb := graphMetrics()
		cb.Running("worker")
		graphQueue(cb, pool)
		w := ix.Worker(jobs.Config{Name: "hagane", Lease: 15 * time.Minute, Logger: slog.Default(), Metrics: cb.Jobs()})
		go func() {
			if err := w.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("graph embeddings stopped", "err", err)
			}
		}()
		slog.Info("graph embeddings", "model", p.Model().Name, "backfilled", n)
		ie := &issuesem.Embedder{Hagane: hagane, Graph: pool, Provider: p, Logger: slog.Default()}
		go func() {
			if err := ie.Run(ctx, 10*time.Second); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("issue embeddings stopped", "err", err)
			}
		}()
	}
	if os.Getenv("HAGANE_GRAPH_REFERENCE_DATABASE_URL") != "" {
		pool, err := open("HAGANE_GRAPH_REFERENCE_DATABASE_URL", graphdb.RoleReference)
		if err != nil {
			return nil, err
		}
		w, err := referenceWorker(ctx, pool)
		if err != nil {
			stop()
			return nil, fmt.Errorf("HAGANE_GRAPH_REFERENCE_DATABASE_URL: %w", err)
		}
		w.Observe = metrics.Runner("graph_dependencies")
		graphMetrics().Running("reference")
		go func() {
			if err := w.Run(ctx, time.Minute); err != nil && !errors.Is(err, context.Canceled) {
				slog.Error("graph dependencies stopped", "err", err)
			}
		}()
		ecos := slices.Sorted(maps.Keys(w.Packages))
		if w.Fetcher != nil {
			ecos = append([]string{reference.EcosystemGo}, ecos...)
		}
		slog.Info("graph dependencies", "fetching", ecos, "advisories", w.Advisories != nil, "never", w.Private)
	}
	return stop, nil
}

// referenceRegistries are where the reference tier fetches each
// ecosystem's packages from, unless HAGANE_GRAPH_REFERENCE_REGISTRIES
// says otherwise: the public registries, as Codeboard knows them.
// Nothing is fetched for a repo until it turns fetching on.
var referenceRegistries = []struct{ eco, url string }{
	{reference.EcosystemGo, "https://proxy.golang.org"},
	{reference.EcosystemCargo, "https://static.crates.io"},
	{reference.EcosystemNPM, "https://registry.npmjs.org"},
	{reference.EcosystemPyPI, "https://pypi.org"},
	{reference.EcosystemMaven, "https://repo1.maven.org/maven2"},
	{reference.EcosystemNuGet, "https://api.nuget.org/v3/index.json"},
}

// referenceWorker fetches the public dependencies that repos fetching
// them use into the reference tier, resolves their uses into it, and
// imports OSV's advisories for them (docs/design/s5-graph.md, §3.2). Its
// settings are Codeboard's under HAGANE_GRAPH_:
//
//	HAGANE_GRAPH_REFERENCE_FETCH       on (the default) or off
//	HAGANE_GRAPH_REFERENCE_REGISTRIES  eco=url,... (default every ecosystem's
//	                                   public registry: go, cargo, npm, pypi,
//	                                   maven, nuget); one left out isn't fetched
//	HAGANE_GRAPH_REFERENCE_GOSUMDB     Go's checksum database (sum.golang.org)
//	HAGANE_GRAPH_REFERENCE_CARGO_INDEX a crates.io mirror's sparse index
//	HAGANE_GRAPH_ADVISORIES            off, or the ecosystems to import OSV's
//	                                   advisories for (default all six), daily
//	HAGANE_GRAPH_ADVISORIES_URL        an OSV mirror
//	HAGANE_GRAPH_REFERENCE_PRUNE_AFTER how long a dependency version no graph
//	                                   needs is kept after its last fetch
//	                                   (default 720h); 0 keeps every version
//
// Every fetch goes through the egress client, which refuses redirects and
// private addresses unless HAGANE_GRAPH_REFERENCE_ALLOW_PRIVATE=1 (a mirror
// on the LAN). Packages an org lists as private are never fetched, in any
// ecosystem, nor are Go modules under HAGANE_BASE_URL's host (Hagane's own
// repos).
func referenceWorker(ctx context.Context, pool *pgxpool.Pool) (*reference.Worker, error) {
	lookup := func(k string) (string, bool) {
		v, ok := os.LookupEnv("HAGANE_GRAPH_" + strings.TrimPrefix(k, "CODEBOARD_"))
		if !ok && airgapped() {
			// Nothing public by default (docs/design/shipping.md, decision
			// 20): no registries, and no advisories but from a mirror.
			switch k {
			case "CODEBOARD_REFERENCE_REGISTRIES":
				return "", true
			case "CODEBOARD_ADVISORIES":
				if u := os.Getenv("HAGANE_GRAPH_ADVISORIES_URL"); u == "" {
					return "off", true
				}
			}
		}
		return v, ok
	}
	if airgapped() && os.Getenv("HAGANE_GRAPH_REFERENCE_REGISTRIES") != "" && os.Getenv("HAGANE_GRAPH_REFERENCE_GOSUMDB") == "" &&
		strings.Contains(os.Getenv("HAGANE_GRAPH_REFERENCE_REGISTRIES"), "go=") {
		return nil, errors.New("HAGANE_AIRGAPPED: set HAGANE_GRAPH_REFERENCE_GOSUMDB to a checksum database mirror, or off to trust the Go mirror")
	}
	cfg, err := reference.ConfigFrom(func(k string) (string, bool) {
		v, ok := lookup(k)
		if !ok && k == "CODEBOARD_REFERENCE_REGISTRIES" {
			regs := make([]string, len(referenceRegistries))
			for i, r := range referenceRegistries {
				regs[i] = r.eco + "=" + r.url
			}
			return strings.Join(regs, ","), true
		}
		return v, ok
	})
	if err != nil {
		return nil, err
	}
	private := os.Getenv("HAGANE_GRAPH_REFERENCE_ALLOW_PRIVATE") == "1"
	cfg.HTTP = egress.Client(private, 5*time.Minute)
	w := &reference.Worker{Pool: pool, Log: slog.Default(), Packages: map[string]reference.PackageFetcher{}}
	w.PruneAfter = reference.DefaultPruneAfter
	if v := os.Getenv("HAGANE_GRAPH_REFERENCE_PRUNE_AFTER"); v != "" {
		if w.PruneAfter, err = time.ParseDuration(v); err != nil || w.PruneAfter < 0 {
			return nil, fmt.Errorf("HAGANE_GRAPH_REFERENCE_PRUNE_AFTER: want a duration such as 720h, or 0 (got %q)", v)
		}
	}
	if u, err := url.Parse(os.Getenv("HAGANE_BASE_URL")); err == nil && u.Hostname() != "" {
		w.Private = u.Hostname()
	}
	if cfg.Enabled(reference.EcosystemGo) {
		if w.Fetcher, err = reference.NewGoFetcher(cfg, reference.DBTreeState{Pool: pool, Ctx: ctx}); err != nil {
			return nil, err
		}
	}
	packages := map[string]func(reference.Config) (reference.PackageFetcher, error){
		reference.EcosystemCargo: func(c reference.Config) (reference.PackageFetcher, error) { return reference.NewCargoFetcher(c) },
		reference.EcosystemNPM:   func(c reference.Config) (reference.PackageFetcher, error) { return reference.NewNPMFetcher(c) },
		reference.EcosystemPyPI:  func(c reference.Config) (reference.PackageFetcher, error) { return reference.NewPyPIFetcher(c) },
		reference.EcosystemMaven: func(c reference.Config) (reference.PackageFetcher, error) { return reference.NewMavenFetcher(c) },
		reference.EcosystemNuGet: func(c reference.Config) (reference.PackageFetcher, error) { return reference.NewNuGetFetcher(c) },
	}
	for eco, newFetcher := range packages {
		if !cfg.Enabled(eco) {
			continue
		}
		f, err := newFetcher(cfg)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", eco, err)
		}
		w.Packages[eco] = f
	}
	if cfg.Fetch {
		if w.Advisories, err = reference.AdvisoryConfigFrom(lookup); err != nil {
			return nil, err
		}
		if w.Advisories != nil {
			w.Advisories.HTTP = egress.Client(private, 30*time.Minute)
		}
	}
	return w, nil
}

// issueSimilarity is the least similarity a semantic issue match has to a
// query, and to another issue, for the embedding model.
func issueSimilarity() (query, like float64) {
	name := os.Getenv("HAGANE_EMBEDDING_MODEL")
	if name == "" {
		name = "nomic-embed-text"
	}
	known, _ := embeddings.KnownModel(name)
	return known.MinSimilarity, known.IssueSimilarThreshold
}

// searchNode joins the issue index's nodes, when HAGANE_SEARCH_DIR says
// where to keep its shards.
func searchNode(ctx context.Context, pool *pgxpool.Pool) (*searchidx.Node, error) {
	cfg := searchidx.Config{Pool: pool, Dir: os.Getenv("HAGANE_SEARCH_DIR"), Name: os.Getenv("HAGANE_SEARCH_NODE"),
		Advertise: os.Getenv("HAGANE_SEARCH_ADVERTISE"), Logger: slog.Default(),
		TLS: searchidx.TLSFiles{CA: os.Getenv("HAGANE_SEARCH_TLS_CA"), Cert: os.Getenv("HAGANE_SEARCH_TLS_CERT"), Key: os.Getenv("HAGANE_SEARCH_TLS_KEY")}}
	if cfg.Dir == "" {
		return nil, nil
	}
	var err error
	if cfg.Name == "" {
		if cfg.Name, err = os.Hostname(); err != nil {
			return nil, fmt.Errorf("HAGANE_SEARCH_NODE is unset: %w", err)
		}
	}
	for key, n := range map[string]*int{"HAGANE_SEARCH_SHARDS": &cfg.Shards, "HAGANE_SEARCH_REPLICAS": &cfg.Replicas} {
		if v := os.Getenv(key); v != "" {
			if *n, err = strconv.Atoi(v); err != nil || *n <= 0 {
				return nil, fmt.Errorf("%s %q isn't a number above 0", key, v)
			}
		}
	}
	listen := os.Getenv("HAGANE_SEARCH_LISTEN")
	if listen == "" {
		listen = "127.0.0.1:0"
	}
	if cfg.Listener, err = net.Listen("tcp", listen); err != nil {
		return nil, fmt.Errorf("HAGANE_SEARCH_LISTEN: %w", err)
	}
	if a, ok := cfg.Listener.Addr().(*net.TCPAddr); ok && a.IP.IsUnspecified() && cfg.Advertise == "" {
		return nil, errors.Join(errors.New("HAGANE_SEARCH_ADVERTISE is needed when HAGANE_SEARCH_LISTEN names no address"), cfg.Listener.Close())
	}
	n, err := searchidx.Start(ctx, cfg)
	if err != nil {
		return nil, errors.Join(err, cfg.Listener.Close())
	}
	slog.Info("issue index", "node", cfg.Name, "addr", cfg.Listener.Addr().String())
	return n, nil
}

// fixtureAliceGitdb is alice's gitdb id with the fake git.
const fixtureAliceGitdb = 1

func serve(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	seed := fs.Bool("fixture", false, "migrate and seed the development fixture into an empty database")
	_ = fs.Parse(args)

	stopTracing, err := tracing.Setup(ctx)
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = stopTracing(sctx)
	}()

	if *seed {
		if err := migrate(ctx); err != nil {
			return err
		}
		owner, _ := env("HAGANE_MIGRATE_DATABASE_URL")
		pool, err := pgxpool.New(ctx, owner)
		if err != nil {
			return err
		}
		err = fixture.Seed(ctx, pool, specmeta.Scopes)
		if err == nil && os.Getenv("HAGANE_GITDB_ADDR") == "" {
			// alice pushes the fake git's fixture workflows (below), so she
			// needs a gitdb id for their runs and schedules to be hers. A
			// real gitdb's ids come from sync-gitdb-users instead.
			_, err = pool.Exec(ctx, `UPDATE principals SET gitdb_id = $1 WHERE id = $2 AND gitdb_id IS NULL`, fixtureAliceGitdb, fixture.Alice)
		}
		pool.Close()
		if err != nil {
			return fmt.Errorf("seed the fixture (into an empty database only): %w", err)
		}
	}
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return err
	}
	// The maintenance mode: every connection is read-only while it is
	// (docs/design/maintenance-and-upgrades.md, part 1).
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
	stopProcess, err := startProcess(ctx, pool, "serve")
	if err != nil {
		return err
	}
	defer stopProcess()
	metrics.Pool(pool, "hagane")
	metrics.Backlogs(pool)
	if err := serveMetrics(ctx, pool); err != nil {
		return err
	}
	addr := listenAddr()

	valkeyState, results, closeValkey, err := openValkey(ctx)
	if err != nil {
		return err
	}
	defer closeValkey()

	var git server.Git
	var graph server.Graph
	graphName := "none (HAGANE_GRAPH_DATABASE_URL is unset)"
	gitdbName := "fake (in memory)"
	if a := os.Getenv("HAGANE_GITDB_ADDR"); a != "" {
		g, err := dialGitdb(results)
		if err != nil {
			return err
		}
		defer g.Close()
		git, gitdbName = g, a
	} else {
		fake := server.NewFakeGit(fixture.Now, fixture.Branches, fixture.RepoWidgets, fixture.RepoSite, fixture.RepoHandbook)
		fake.UserIDs = map[string]int64{"alice": fixtureAliceGitdb}
		fake.SeedWorkflows(fixture.RepoWidgets, fixtureAliceGitdb)
		git = fake
		// A branch whose change the sample graph knows, for a pull
		// request's Impact tab.
		fake.MoveAs(fixture.RepoWidgets, "store-pool", fake.Tip(fixture.RepoWidgets, "main"), 0)
		fake.Push(fixture.RepoWidgets, "store-pool", "Pool the store's connections", map[string]string{
			"internal/store/store.go": "package store\n", "docs/pooling.md": "# Pooling\n"})
		// Without a graph database, widgets gets a sample graph for the
		// Graph tab.
		fg := server.NewFakeGraph()
		fg.Put(fixture.RepoWidgets, "main", server.SampleGraph("main", fake.Tip(fixture.RepoWidgets, "main"), fixture.Now))
		graph, graphName = fg, "fake (a sample for widgets)"
	}
	var issueSem server.IssueSemantic
	if g, is, closeGraph, err := openGraph(ctx, git, pool, results); err != nil {
		return err
	} else if g != nil {
		defer closeGraph()
		graph, graphName, issueSem = g, "the graph database", is
	}
	slog.Info("code graph", "from", graphName)
	base := baseURL(addr)
	if g, ok := git.(*gitdb.Git); ok {
		if err := g.CheckIssuer(ctx, base, server.GitdbAudience); err != nil {
			slog.Warn("git tokens won't work", "err", err)
		}
		if err := g.CheckActAs(ctx); err != nil {
			slog.Warn("gitdb calls for signed-in users will be refused", "err", err)
		}
	}
	base0, err := serveSecrets(ctx)
	if err != nil {
		return err
	}
	// Enterprises' own keys (docs/design/customer-kms.md): what is sealed
	// in an enterprise's scope goes under its DEKs; the rest, and the
	// instance's own keys, under the instance sealer.
	keys := kms.NewKeyring(base0, db.New(pool), kms.ProvidersFromEnv(base0))
	var seal secrets.Sealer = keys
	is := issuer.New(pool, issuer.Options{URL: base, Keys: issuerKeys(base0, pool), Discovery: server.OIDCDiscovery(base)})
	if err := is.Init(ctx); err != nil {
		return err
	}
	if _, ok := seal.(*secrets.Transit); !ok {
		slog.Warn("issuer: signing keys are in the database (development); set HAGANE_BAO_ADDR to keep them in OpenBao")
	}
	slog.Info("issuer", "keys", is.Backend())
	aud := os.Getenv("HAGANE_SPIFFE_AUDIENCE")
	if aud == "" {
		aud = base
	}
	sv := spiffe.New(pool, spiffe.Options{Audience: aud, HTTP: spiffeHTTP()})
	go refreshBundles(ctx, sv)
	// Outside agents' grants are addressed to Hagane's issuer, its base URL.
	wv := wag.New(pool, wag.Options{Audience: base,
		HTTP: egress.Client(os.Getenv("HAGANE_WAG_ALLOW_PRIVATE") == "1", 15*time.Second)})
	go refreshIssuers(ctx, wv)
	var gitURL string // Hagane's, when it serves git (below)
	if os.Getenv("HAGANE_GITDB_GIT_URL") != "" {
		gitURL = base
	}
	sshURL := os.Getenv("HAGANE_GIT_SSH_URL")
	if u, err := url.Parse(sshURL); sshURL != "" && (err != nil || u.Scheme != "ssh" || u.Host == "" || (u.Path != "" && u.Path != "/")) {
		return fmt.Errorf("HAGANE_GIT_SSH_URL %q: want ssh://git@host[:port]", sshURL)
	}
	blobs, err := blobstore.FromEnv(ctx)
	if err != nil {
		return err
	}
	if blobs != nil {
		slog.Info("attachments and actions artifacts", "store", blobs.Name())
	} else {
		slog.Warn("attachments and actions artifacts: HAGANE_BLOB_URL is unset, so nobody can upload any")
	}
	var mailer mail.Sender // nil, not a nil *mail.SMTP, when there is none
	if v := os.Getenv("HAGANE_SMTP_URL"); v != "" {
		m, err := mail.NewSMTP(v, os.Getenv("HAGANE_EMAIL_FROM"))
		if err != nil {
			return fmt.Errorf("HAGANE_SMTP_URL and HAGANE_EMAIL_FROM: %w", err)
		}
		mailer = m
		slog.Info("email", "server", m.Host())
	} else {
		slog.Info("email: HAGANE_SMTP_URL is unset, so notifications aren't mailed")
	}
	var quota int64
	if v := os.Getenv("HAGANE_ACTIONS_ARTIFACT_QUOTA"); v != "" {
		if quota, err = strconv.ParseInt(v, 10, 64); err != nil || quota <= 0 {
			return fmt.Errorf("HAGANE_ACTIONS_ARTIFACT_QUOTA %q isn't a number of bytes", v)
		}
	}
	var attachmentQuota int64
	if v := os.Getenv("HAGANE_ATTACHMENT_QUOTA"); v != "" {
		if attachmentQuota, err = strconv.ParseInt(v, 10, 64); err != nil || attachmentQuota <= 0 {
			return fmt.Errorf("HAGANE_ATTACHMENT_QUOTA %q isn't a number of bytes", v)
		}
	}
	var chatAttachmentQuota int64
	if v := os.Getenv("HAGANE_CHAT_ATTACHMENT_QUOTA"); v != "" {
		if chatAttachmentQuota, err = strconv.ParseInt(v, 10, 64); err != nil || chatAttachmentQuota <= 0 {
			return fmt.Errorf("HAGANE_CHAT_ATTACHMENT_QUOTA %q isn't a number of bytes", v)
		}
	}
	var releaseQuota int64
	if v := os.Getenv("HAGANE_RELEASE_QUOTA"); v != "" {
		if releaseQuota, err = strconv.ParseInt(v, 10, 64); err != nil || releaseQuota <= 0 {
			return fmt.Errorf("HAGANE_RELEASE_QUOTA %q isn't a number of bytes", v)
		}
	}
	orgStorageQuota, err := orgStorageQuotaEnv()
	if err != nil {
		return err
	}
	var lfsQuota, lfsMaxObject int64
	for name, to := range map[string]*int64{"HAGANE_LFS_QUOTA": &lfsQuota, "HAGANE_LFS_MAX_OBJECT": &lfsMaxObject} {
		if v := os.Getenv(name); v != "" {
			if *to, err = strconv.ParseInt(v, 10, 64); err != nil || *to <= 0 {
				return fmt.Errorf("%s %q isn't a number of bytes", name, v)
			}
		}
	}
	lfsDirect, err := lfsDirect(os.Getenv("HAGANE_LFS_DIRECT"), blobs)
	if err != nil {
		return err
	}
	if blobs != nil {
		// Under an enterprise's own key when what is written is in its
		// scope; as before otherwise, and for every blob already there.
		blobs = blobstore.NewEncrypted(blobs, keys)
	}
	var cacheQuota int64
	if v := os.Getenv("HAGANE_ACTIONS_CACHE_QUOTA"); v != "" {
		if cacheQuota, err = strconv.ParseInt(v, 10, 64); err != nil || cacheQuota <= 0 {
			return fmt.Errorf("HAGANE_ACTIONS_CACHE_QUOTA %q isn't a number of bytes", v)
		}
	}
	pkgProxy, err := packageProxyOptions()
	if err != nil {
		return err
	}
	registry, err := registryOptions(ctx, seal, pool)
	if err != nil {
		return err
	}
	attestKeys, err := attestKeyring(ctx, seal, pool)
	if err != nil {
		return err
	}
	backupEvery, backupWindow, err := backupConfig()
	if err != nil {
		return err
	}
	registry.Window = backupWindow // deleted images wait out the restore window too
	packageQuota, err := packageQuotaFromEnv()
	if err != nil {
		return err
	}
	snapshotBuilds, err := mavenSnapshotBuildsFromEnv()
	if err != nil {
		return err
	}
	ix, err := searchNode(ctx, pool)
	if err != nil {
		return err
	}
	var issueIndex search.IssueIndex
	if ix != nil {
		issueIndex = ix
		defer func() { _ = ix.Close() }()
	}
	imports, importers, err := importOptions()
	if err != nil {
		return err
	}
	// Signing in and out while the cell can't write keeps to Valkey
	// (docs/design/maintenance-and-upgrades.md, decision 11).
	var win *window.Window
	if valkeyState != nil {
		win = window.New(valkeyState.Client)
	}
	limiter, err := rateLimits(valkeyState)
	if err != nil {
		return err
	}
	sigs, closeSignals, err := openSignals(ctx, dsn)
	if err != nil {
		return err
	}
	defer closeSignals()
	geo, err := openGeo(sigs)
	if err != nil {
		return err
	}
	defer geo.Close()
	// One listener wakes this process's pollers (NOTIFY hagane_wake).
	wakes := wake.New()
	slackApp := slack.App{ClientID: os.Getenv("HAGANE_SLACK_CLIENT_ID"), ClientSecret: os.Getenv("HAGANE_SLACK_CLIENT_SECRET"),
		SigningSecret: os.Getenv("HAGANE_SLACK_SIGNING_SECRET"), HTTP: imports.HTTP}
	// Local accounts' new passwords: the bundled breached list, and the
	// Pwned Passwords range API when the install names one.
	breach := localpw.Breach{URL: os.Getenv("HAGANE_PWNED_PASSWORDS_URL")}
	// Hosted audit tables: Hagane's own bucket, which its Iceberg REST
	// catalog vends read credentials for.
	lakeHTTP, err := lakeClient()
	if err != nil {
		return err
	}
	hosted, err := auditLakeHosted(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = hosted.Close() }()
	srv := server.NewServer(&store.Store{Pool: pool}, git, server.Options{AuditLakeHosted: hosted, Breach: breach, Slack: slackApp, Licence: server.LicenceOptions{File: os.Getenv("HAGANE_LICENCE_FILE"), Enforce: os.Getenv("HAGANE_LICENCE_ENFORCE") == "1"}, Import: imports, Issuer: is, SPIFFE: sv, WAG: wv, Secrets: seal, Keys: keys, GitURL: gitURL, GitSSHURL: sshURL, BaseURL: base,
		Blobs: blobs, AttachmentQuota: attachmentQuota, ChatAttachmentQuota: chatAttachmentQuota, ReleaseQuota: releaseQuota, LFSQuota: lfsQuota, LFSMaxObject: lfsMaxObject, LFSDirect: lfsDirect, Mail: mailer, Graph: graph, IssueSemantic: issueSem, IssueIndex: issueIndex, Registry: registry, PackageProxy: pkgProxy, PackageQuota: packageQuota, MavenSnapshotBuilds: snapshotBuilds, Attest: attestKeys,
		Limiter: limiter, State: valkeyState, Results: results, Signals: sigs, Geo: geo, Wake: wakes, Maintenance: maint, Window: win,
		OrgStorageQuota: orgStorageQuota, Health: healthOptions(valkeyState, blobs)})
	if lfsDirect {
		go srv.CheckLFSUploads(ctx, time.Minute)
	}
	mux := http.NewServeMux()
	native := server.New(srv)
	mux.Handle("/api/", native)
	mux.Handle(webhook.GiteaPath+"/", giteacompat.New(native, srv.NumLookup(), base)) // for tools made for Gitea
	mux.Handle("/unsubscribe/", srv.Unsubscribe())
	mux.Handle(server.SlackEventsPath, srv.SlackHandler()) // the Slack app's (D12)
	mux.Handle(server.SlackCommandsPath, srv.SlackHandler())
	mux.Handle("/licences.txt", notices.Handler())
	mux.Handle(server.RegistryTokenPath, srv.RegistryToken())
	// Each org's npm registry, and later PyPI's and Maven's (docs/design/packages.md).
	mux.Handle(server.PackagesPrefix, srv.Packages())
	// The audit lake's read-only Iceberg REST catalog, for hosted tables.
	mux.Handle(server.IcebergPrefix+"/", srv.Iceberg())
	mux.Handle(server.AttestationKeysPath, srv.AttestationKeys())
	// The Actions runner protocol (S4), for forgejo-runner and gitea-runner.
	oidc := actions.NewOIDCIssuer(pool, base, actionsKeys(seal, pool), nil)
	if err := oidc.Init(ctx); err != nil {
		return err
	}
	slog.Info("actions issuer", "url", oidc.URL(), "keys", oidc.Backend())
	runs := actions.NewService(&store.Store{Pool: pool}, actions.Options{URL: base, DefaultActionsURL: defaultActionsURL(base), Secrets: seal, OIDC: oidc, Blobs: blobs,
		ArtifactQuota: quota, CacheQuota: cacheQuota, OrgStorageQuota: orgStorageQuota, BlobWindow: backupWindow, Maintenance: maint})
	mux.Handle(actions.Prefix+"/", runs.Handler())
	mux.Handle(actions.ArtifactPath, runs.ArtifactHandler()) // ACTIONS_RESULTS_URL is Hagane's URL
	// Signing in and out, and SCIM's provisioning (deprovisioning above
	// all), go on while only an expired licence refuses writes.
	login.New(pool, login.Options{BaseURL: base, Secrets: seal, Breach: breach, Refusing: signInRefused(maint), Window: win,
		GitAccount: func(ctx context.Context, id uuid.UUID) {
			// Their first git token tries again; hagane sync-gitdb-users too.
			if err := srv.UserInGitdb(ctx, id, "login"); err != nil {
				slog.WarnContext(ctx, "login: the person's gitdb account", "principal", id, "err", err)
			}
		},
		Signal: srv.RecordSignal}).Register(mux)
	so := scim.Options{BaseURL: base, Issuer: base, Refusing: func() (string, time.Duration, bool) {
		st := maint.State()
		return st.Message(), st.RetryAfter(time.Now()), !st.Writable() && !st.KeepDatabase
	}}
	if g, ok := git.(*gitdb.Git); ok {
		so.Gitdb = g
	}
	scim.New(pool, so).Register(mux)
	// The IdPs' Shared Signals (CAEP, RISC): their keys are fetched as any
	// other outside URL is.
	ssf.New(pool, ssf.Options{BaseURL: base, HTTPClient: egress.Client(false, 10*time.Second), Refusing: signInRefused(maint)}).Register(mux)
	// Hagane's own Shared Signals, to receivers the enterprises' owners
	// let have them: SETs signed with keys of their own (purpose ssf).
	// ES256, and ES384 for receivers leaving P-256 (00693).
	ssfKeys := issuer.New(pool, issuer.Options{URL: base, Keys: ssfSigningKeys(base0, pool)})
	if err := ssfKeys.Init(ctx); err != nil {
		return err
	}
	// The ES384 key is made the first time it's needed (EnsureES384), so
	// an OpenBao policy without it doesn't stop the server starting.
	ssfKeys384 := issuer.New(pool, issuer.Options{URL: base, Keys: ssfSigningKeysES384(base0, pool), Alg: jose.ES384})
	ssfTx := ssf.NewTransmitter(pool, ssf.TransmitterOptions{BaseURL: base, Keys: ssfKeys, KeysES384: ssfKeys384, Secrets: seal,
		HTTPClient: egress.Client(os.Getenv("HAGANE_SSF_ALLOW_PRIVATE") == "1", 10*time.Second), Refusing: signInRefused(maint)})
	ssfTx.Register(mux)
	srv.SetSSFES384(ssfTx.EnsureES384)
	go ssfTx.Run(ctx, 5*time.Second)
	is.Register(mux)
	gw, err := mcpgw.New("http://"+addr+"/api/v1", &http.Client{Timeout: 30 * time.Second, Transport: tracing.Transport(nil)})
	if err != nil {
		return err
	}
	mux.Handle("/mcp", srv.MCPAuth(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return gw }, nil)))
	// Outside agents' workload authorization grants (docs/design/wag.md).
	mux.Handle(server.OAuthTokenPath, srv.OAuthToken())
	// OAuth apps (docs/guides/oauth-apps.md): Hagane as an OpenID provider.
	// The token endpoint is the one above, at Gitea's paths too.
	mux.Handle(server.OAuthLoginTokenPath, srv.OAuthToken())
	mux.Handle(server.OAuthAccessTokenPath, srv.OAuthToken())
	mux.Handle(server.OAuthAuthorizePath, srv.OAuthAuthorize())
	mux.Handle(server.OAuthUserinfoPath, srv.OAuthUserinfo())
	// hags signing in from a browser (RFC 8628).
	mux.Handle(server.DeviceCodePath, srv.DeviceCode())
	mux.Handle("/.well-known/oauth-authorization-server", srv.OAuthMetadata())
	mux.Handle(server.MCPResourceMetadataPath, srv.MCPResourceMetadata())
	mux.Handle("/.well-known/oauth-protected-resource", srv.MCPResourceMetadata())
	// The SPA owns every path the mounts above don't claim, but git's
	// (/{owner}/{repo}.git/...), proxied to gitdb's router when it's set, and
	// git-lfs's below it, which are Hagane's own.
	app, lfs := web.Handler(), srv.LFS()
	spa := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if server.IsLFSPath(r) {
			lfs.ServeHTTP(w, r)
			return
		}
		app.ServeHTTP(w, r)
	})
	if u := os.Getenv("HAGANE_GITDB_GIT_URL"); u != "" {
		target, err := url.Parse(u)
		if err != nil || target.Scheme == "" || target.Host == "" {
			return fmt.Errorf("HAGANE_GITDB_GIT_URL: %q isn't a URL", u)
		}
		var rt http.RoundTripper
		if ca := os.Getenv("HAGANE_GITDB_CA_FILE"); ca != "" && target.Scheme == "https" {
			tc, err := gitdb.TLSConfig(ca)
			if err != nil {
				return err
			}
			t := http.DefaultTransport.(*http.Transport).Clone()
			t.TLSClientConfig = tc
			rt = t
		}
		gp := srv.GitProxy(target, rt)
		mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if server.IsGitPath(r) {
				gp.ServeHTTP(w, r)
				return
			}
			spa.ServeHTTP(w, r)
		}))
	} else {
		mux.Handle("/", spa)
	}

	if l := os.Getenv("HAGANE_AUTHZ_LISTEN"); l != "" {
		stopAuthz, err := serveAuthz(ctx, pool, l, git, srv)
		if err != nil {
			return err
		}
		defer stopAuthz()
	}
	if err := serveIssuerTLS(ctx, is); err != nil {
		return err
	}

	anchors, err := anchorStore(ctx)
	if err != nil {
		return err
	}
	if anchors != nil {
		// A database restored to a cut, and not reconciled, doesn't serve.
		if err := restore.Gate(ctx, pool, anchors); err != nil {
			return err
		}
	}
	worker, err := auditWorker(pool, seal, sigs, anchors, oidc, hosted.Options(), lakeHTTP)
	if err != nil {
		return err
	}
	go worker.Run(ctx, 15*time.Second)
	// Backups: a restore point in every database each hour, checked
	// against their WAL archives (docs/design/backup-restore.md).
	var manifests backup.Manifests // not a nil *S3: that isn't a nil interface
	if anchors != nil {
		manifests = anchors
	}
	if err := runBackups(ctx, pool, sigs, git, manifests, backupEvery, backupWindow); err != nil {
		return err
	}
	go webhook.New(pool, webhook.Options{AllowPrivate: os.Getenv("HAGANE_WEBHOOK_ALLOW_PRIVATE") == "1",
		AllowedHosts: egress.Hosts(os.Getenv("HAGANE_WEBHOOK_ALLOWED_HOSTS")), Secrets: seal, URL: base, Wake: wakes}).
		Run(ctx, 2*time.Second)
	var purger purge.Git = fakePurge{}
	if g, ok := git.(*gitdb.Git); ok {
		purger = g
	}
	pw := purge.New(pool, purger, nil)
	if g, ok := graph.(purge.Graph); ok {
		pw.Graph = g // a purged repo's graphs go with it
	}
	go pw.Run(ctx, time.Hour)
	// Push events: gitdb's ref stream into the outbox and open pull requests.
	go srv.RunPushes(ctx)
	// Job logs: runners' writes wake the streams following them.
	go srv.RunJobLogFeed(ctx)
	// Chat: messages wake the streams and sockets following their conversations.
	go srv.RunChatFeed(ctx)
	go wakes.Listen(ctx, pool)
	// Credentials and repo metadata: kept while the listener is connected.
	if os.Getenv("HAGANE_AUTH_CACHE") != "off" {
		go srv.RunAuthCache(ctx)
	}
	// Enterprises' own keys: checked every minute, and what was sealed
	// under a retired DEK or before the key sealed again.
	go keys.Run(ctx, pool)
	// Security signals: gitdb's git access stream, the writer, anchors and
	// retention.
	go srv.RunSignals(ctx)
	// The code graph: every pushed branch's graph built from gitdb.
	builders := 1
	if v := os.Getenv("HAGANE_GRAPH_BUILDERS"); v != "" {
		if builders, err = strconv.Atoi(v); err != nil || builders < 0 {
			return errors.New("HAGANE_GRAPH_BUILDERS must be a number of builds at once")
		}
	}
	go srv.RunGraphBuilds(ctx, builders, 2*time.Second)
	// Imports: repos from other forges, planned and brought over.
	srv.RunImports(ctx, importers, 2*time.Second)
	// Auto-merge: pull requests merged as whoever enabled it, once nothing blocks them.
	go srv.RunAutoMerge(ctx, 2*time.Second)
	// Merge queues: batches built, tested by their statuses, and landed.
	go srv.RunMergeQueue(ctx, 5*time.Second)
	// Restacks: pull requests stacked on one the queue or a push merged move onto its base.
	go srv.RunRestacks(ctx, 2*time.Second)
	// Notifications: people's inboxes, from the outbox.
	go srv.RunNotifications(ctx, 2*time.Second)
	// Agent tasks: started by assigning, labelling and mentioning agents (00161).
	go srv.RunAgentTaskTriggers(ctx, 2*time.Second)
	// Email: those notifications, to who wants them mailed.
	go srv.RunEmails(ctx, 10*time.Second)
	go srv.RunWindow(ctx, 5*time.Second)
	// gitdb's own read-only, in step with the window (gitdb M3).
	go srv.RunGitdbMaintenance(ctx, 5*time.Second)
	// Actions: workflows run for pushes and pull requests.
	go srv.RunActions(ctx, runs, 2*time.Second)
	// Actions housekeeping: zombie and timed-out tasks, abandoned jobs,
	// gone runners, expired artifacts, runs past retention.
	go runs.RunHousekeeping(ctx, time.Minute)
	go srv.RunAttachments(ctx, 10*time.Minute)
	// Org storage: counters reconciled, owners warned (00510).
	go srv.RunStorage(ctx, time.Minute)
	// Org exports (#12): written to the blob store in parts, kept 7 days.
	if bundles, ok := git.(export.Bundles); ok && blobs != nil {
		go export.New(export.Options{Pool: pool, Keys: auditKeys(seal), Blobs: blobs, Bundles: bundles, Packages: srv, Host: strings.TrimSuffix(os.Getenv("HAGANE_BASE_URL"), "/"), TempDir: os.Getenv("HAGANE_EXPORT_DIR")}).Run(ctx, 5*time.Second)
	}
	// Exports brought into an empty org (E3): gitdb must take bundles.
	if repos := srv.ExportRepos(); repos != nil && blobs != nil {
		// It fetches parts from another Hagane or a bucket as the forge
		// importers reach forges; a part may be large, so slowly.
		allow, err := importAllow()
		if err != nil {
			return err
		}
		go export.NewImporter(export.ImportOptions{Pool: pool, Blobs: blobs, Repos: repos, TempDir: os.Getenv("HAGANE_EXPORT_DIR"),
			HTTP: egress.ClientAllowing(allow, 6*time.Hour), Seal: seal}).Run(ctx, 5*time.Second)
	}
	// Chat: messages past their org's or enterprise's retention, unless held (00186).
	go srv.RunChatExpiry(ctx, 10*time.Minute)
	// Evidence: versions past the audit window, unless held (00650).
	go srv.RunEvidencePruning(ctx, 24*time.Hour)
	go srv.RunPackageGarbage(ctx, 10*time.Minute)
	go srv.RunAttestations(ctx, time.Minute)
	go srv.RunPackageRetention(ctx, time.Hour)
	go srv.RunLicence(ctx, time.Hour)
	go srv.RunLocalAccounts(ctx, time.Hour)
	go srv.RunPackageCollect(ctx, 6*time.Hour)
	go srv.RunProjectArchives(ctx, time.Hour)
	go srv.RunMirrors(ctx, time.Minute)
	// The security overview: each repo's alerts, read after pushes, graph builds and uploads, and every six hours.
	go srv.RunVulnerabilities(ctx, time.Minute)
	go srv.RunJira(ctx, 30*time.Second)

	proxies, err := clientip.Parse(os.Getenv("HAGANE_TRUSTED_PROXIES"))
	if err != nil {
		return err
	}
	root := giteacompat.OnHost(os.Getenv("HAGANE_GITEA_HOST"), func(r *http.Request) bool { return server.IsGitPath(r) || server.IsLFSPath(r) }, mux)
	hs := &http.Server{Addr: addr, Handler: metrics.HTTP(proxies.Middleware(srv.MaintenanceHeader(srv.RateLimit(withRegistry(srv, root))))), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	slog.Info("listening", "addr", addr, "gitdb", gitdbName)
	if err := hs.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// importAllow is HAGANE_IMPORT_ALLOW: the private networks imports may
// reach, such as a forge or another Hagane on the company's own.
func importAllow() ([]netip.Prefix, error) { return cidrsFrom("HAGANE_IMPORT_ALLOW") }

// cidrsFrom is the comma-separated ranges (CIDRs) in the variable name.
func cidrsFrom(name string) ([]netip.Prefix, error) {
	var allow []netip.Prefix
	for _, v := range strings.FieldsFunc(os.Getenv(name), func(r rune) bool { return r == ',' || r == ' ' }) {
		p, err := netip.ParsePrefix(v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		allow = append(allow, p.Masked())
	}
	return allow, nil
}

// importOptions is how the importer reaches other forges, and how many
// repos it brings over at once.
func importOptions() (server.ImportOptions, int, error) {
	allow, err := importAllow()
	if err != nil {
		return server.ImportOptions{}, 0, err
	}
	workers := 2
	if v := os.Getenv("HAGANE_IMPORT_WORKERS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return server.ImportOptions{}, 0, errors.New("HAGANE_IMPORT_WORKERS must be a number of repos at once")
		}
		workers = n
	}
	handoff, err := secrets.HandoffFromEnv()
	if err != nil {
		return server.ImportOptions{}, 0, err
	}
	if handoff == nil {
		slog.Info("imports: HAGANE_IMPORT_SECRETS is unset, so no repo can be imported")
	}
	return server.ImportOptions{HTTP: egress.ClientAllowing(allow, 30*time.Second), Handoff: handoff}, workers, nil
}

// refreshBundles keeps the SPIFFE trust domains' bundles fresh, as their
// refresh hints say, until ctx ends.
func refreshBundles(ctx context.Context, sv *spiffe.Verifier) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		if _, err := sv.Refresh(ctx); err != nil {
			slog.Error("spiffe: refresh", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refreshIssuers keeps the agent platforms' issuers' keys fresh (every 5
// minutes), until ctx ends.
func refreshIssuers(ctx context.Context, wv *wag.Verifier) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if _, err := wv.Refresh(ctx); err != nil {
			slog.Error("wag: refresh", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// anchorStore is HAGANE_AUDIT_ANCHOR_BUCKET's bucket, under object lock:
// the audit log's anchors and the backup cuts' manifests. Nil without one.
func anchorStore(ctx context.Context) (*auditlog.S3, error) {
	b := os.Getenv("HAGANE_AUDIT_ANCHOR_BUCKET")
	if b == "" {
		slog.Warn("audit log: no HAGANE_AUDIT_ANCHOR_BUCKET, so no anchors, and retention removes nothing")
		return nil, nil
	}
	st, err := auditlog.NewS3(ctx, auditlog.S3Options{URL: b, Endpoint: os.Getenv("HAGANE_AUDIT_S3_ENDPOINT"),
		PathStyle: os.Getenv("HAGANE_AUDIT_S3_PATH_STYLE") == "1"})
	if err != nil {
		return nil, err
	}
	if err := st.Check(ctx); err != nil {
		return nil, err
	}
	slog.Info("audit anchors", "bucket", b)
	return st, nil
}

// auditWorker is the audit log's background worker: anchors (into
// anchors, if any), SIEM streams (with sigs' signals, if any) and
// retention.
func auditWorker(pool *pgxpool.Pool, seal secrets.Sealer, sigs *signals.Store, anchors *auditlog.S3, oidc auditlake.Signer,
	hosted auditlake.HostedOptions, lakeHTTP *http.Client) (*auditlog.Worker, error) {
	opt := auditlog.Options{AllowPrivate: os.Getenv("HAGANE_AUDIT_STREAM_ALLOW_PRIVATE") == "1", Secrets: seal, Signals: sigs}
	// People in audit records are sealed under a key each, so a shred can
	// destroy them (00520); without a secret store they stay as written.
	if opt.Keys = auditKeys(seal); opt.Keys == nil {
		slog.Warn("audit: no secret store, so people in audit records aren't sealed and a shred only blanks them (HAGANE_BAO_ADDR)")
	}
	opt.Lake = lakeRun{auditlake.New(pool, auditlake.Options{Secrets: seal, Keys: opt.Keys, Tokens: oidc, Signals: sigs,
		Hosted: hosted, HTTP: lakeHTTP})}
	if anchors != nil {
		opt.Anchors = anchors
	}
	if d := os.Getenv("HAGANE_AUDIT_ANCHOR_RETAIN_DAYS"); d != "" {
		n, err := strconv.Atoi(d)
		if err != nil || n < 1 {
			return nil, errors.New("HAGANE_AUDIT_ANCHOR_RETAIN_DAYS must be a number of days")
		}
		opt.Retain = time.Duration(n) * 24 * time.Hour
	}
	return auditlog.New(pool, opt), nil
}

// auditKeys opens audit records' people, or nil without a secret store.
func auditKeys(seal secrets.Sealer) *auditlog.Keys {
	if w := auditlog.SealerWrapper(seal); auditlog.CanSeal(w) {
		return auditlog.NewKeys(w)
	}
	return nil
}

// lakeClient reaches the audit lake's warehouses, token exchanges and
// catalogs: public addresses, and HAGANE_IMPORT_ALLOW's.
func lakeClient() (*http.Client, error) {
	allow, err := importAllow()
	if err != nil {
		return nil, err
	}
	return egress.ClientAllowing(allow, auditlake.HTTPTimeout), nil
}

// auditLakeHosted is HAGANE_AUDIT_LAKE_HOSTED's bucket, for hosted audit
// tables; nil without one.
func auditLakeHosted(ctx context.Context) (*auditlake.Hosted, error) {
	h := auditlake.HostedOptions{Warehouse: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED"),
		Region: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_REGION"), Endpoint: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_ENDPOINT"),
		PublicEndpoint: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_PUBLIC_ENDPOINT"),
		PathStyle:      os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_PATH_STYLE") == "1",
		AccessKey:      os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_ACCESS_KEY"), SecretKey: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_SECRET_KEY"),
		KMSKey: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_KMS_KEY"), ReaderRole: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_READER_ROLE"),
		STSEndpoint: os.Getenv("HAGANE_AUDIT_LAKE_HOSTED_STS_ENDPOINT")}
	if h.Warehouse == "" {
		return nil, nil
	}
	if h.AccessKey == "" {
		// AWS's default chain (AWS_*, a web identity, the instance's role),
		// as the anchors use.
		cfg, err := awsconfig.LoadDefaultConfig(ctx)
		if err != nil {
			return nil, err
		}
		h.Credentials = cfg.Credentials
		if h.Region == "" {
			h.Region = cfg.Region
		}
	}
	st, err := auditlake.OpenHosted(ctx, h)
	if err != nil {
		return nil, err
	}
	slog.Info("audit lake: hosted tables", "warehouse", h.Warehouse, "vends", h.ReaderRole != "")
	return st, nil
}

// lakeRun is the Iceberg export as one of the audit worker's steps.
type lakeRun struct{ x *auditlake.Exporter }

func (l lakeRun) Run(ctx context.Context) error { _, err := l.x.Run(ctx); return err }

// fakePurge purges nothing from the fake gitdb: its repos live in memory.
type fakePurge struct{}

func (fakePurge) PurgeRepo(context.Context, int64) error { return nil }
func (fakePurge) EraseUser(context.Context, int64) error { return nil }
func (fakePurge) EraseOrg(context.Context, string) error { return nil }

func dialGitdb(results *cache.Results) (*gitdb.Git, error) {
	a, err := env("HAGANE_GITDB_ADDR")
	if err != nil {
		return nil, err
	}
	return gitdb.New(gitdb.Config{Addr: a,
		Token: os.Getenv("HAGANE_GITDB_TOKEN"), Insecure: os.Getenv("HAGANE_GITDB_INSECURE") == "1",
		CAFile: os.Getenv("HAGANE_GITDB_CA_FILE"), Results: results})
}

// serveAuthz serves gitdb's AuthzProvider on l until stopped.
func serveAuthz(ctx context.Context, pool *pgxpool.Pool, l string, git server.Git, srv *server.Server) (func(), error) {
	forge, err := strconv.ParseInt(os.Getenv("HAGANE_GITDB_FORGE_ID"), 10, 64)
	if err != nil || forge <= 0 {
		return nil, errors.New("HAGANE_GITDB_FORGE_ID must be the forge's gitdb principal id")
	}
	var (
		lis  net.Listener
		opts []grpc.ServerOption
	)
	if path, ok := strings.CutPrefix(l, "unix://"); ok {
		_ = os.Remove(path) // #nosec G703 -- the socket path is the operator's HAGANE_AUTHZ_LISTEN
		lis, err = net.Listen("unix", path)
	} else {
		cert, kerr := tls.LoadX509KeyPair(os.Getenv("HAGANE_AUTHZ_TLS_CERT"), os.Getenv("HAGANE_AUTHZ_TLS_KEY"))
		if kerr != nil {
			return nil, fmt.Errorf("HAGANE_AUTHZ_LISTEN on TCP needs HAGANE_AUTHZ_TLS_CERT and _KEY: %w", kerr)
		}
		opts = append(opts, grpc.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS13})))
		lis, err = net.Listen("tcp", l)
	}
	if err != nil {
		return nil, err
	}
	hook := os.Getenv("HAGANE_GITDB_POLICY_HOOK") == "1"
	maint := srv.Maintenance()
	orgStorageQuota, err := orgStorageQuotaEnv()
	if err != nil {
		return nil, err
	}
	prov := authz.New(pool, authz.Options{ForgeID: forge, PolicyHook: hook, Refusing: refusing(maint), OrgStorageQuota: orgStorageQuota})
	// A change of mode the database didn't announce (HAGANE_READ_ONLY,
	// Postgres read-only) still makes gitdb ask again.
	maint.OnChange(func(maintenance.State) { prov.Invalidate(&authzv1.Invalidation{All: true}) })
	if g, ok := git.(*gitdb.Git); ok {
		prov.SetHistory(g) // commit rules read the repo's history through gitdb's public API
	}
	if srv != nil { // nil in restore reconcile, which serves no LFS
		prov.SetLFS(srv)
		prov.SetInLine(srv) // git exchanges, counted by the in-line security rules
		prov.SetLeaks(srv)  // leaked-token-push
	}
	// Spans continuing gitdb's traces, and gitdb's calls counted.
	opts = append(opts, grpc.StatsHandler(otelgrpc.NewServerHandler()),
		grpc.ChainUnaryInterceptor(metrics.UnaryServer), grpc.ChainStreamInterceptor(metrics.StreamServer))
	gs := grpc.NewServer(opts...)
	prov.Register(gs)
	prov.RegisterHook(gs)
	lctx, cancel := context.WithCancel(ctx)
	go func() { _ = prov.Listen(lctx) }()
	go func() {
		if err := gs.Serve(lis); err != nil {
			slog.Error("authz: serve", "err", err)
		}
	}()
	slog.Info("authz provider and policy hook listening", "addr", l, "forge", forge, "policy_hook", hook)
	return func() {
		cancel()
		// gitdb's routers keep streams open: wait a little for calls in
		// flight, then close them.
		done := make(chan struct{})
		go func() { gs.GracefulStop(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			gs.Stop()
		}
	}, nil
}

func syncUsers(ctx context.Context) error {
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	g, err := dialGitdb(nil)
	if err != nil {
		return err
	}
	defer g.Close()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	n, err := g.SyncPrincipals(ctx, pool, baseURL(listenAddr()))
	slog.Info("synced users into gitdb", "count", n)
	return err
}

func scimToken(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("scim-token", flag.ContinueOnError)
	holder := fs.String("holder", "", "who the token is for, when not the IdP itself (such as forge-operator); minting retires only this holder's earlier tokens")
	out := fs.String("out", "", "write the token alone to this file instead of printing the base URL and token")
	const usage = "usage: hagane scim-token <idp-slug> [--holder <name>] [--out <file>]"
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return errors.New(usage)
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New(usage)
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	tok, err := scim.MintToken(ctx, pool, args[0], *holder, time.Now().UTC())
	if err != nil {
		return err
	}
	if *out != "" {
		return os.WriteFile(*out, []byte(tok+"\n"), 0o600) // #nosec G703 -- the operator's -out file, written 0600
	}
	fmt.Printf("SCIM base URL: %s/scim/v2\nToken: %s\n", baseURL(listenAddr()), tok)
	return nil
}

// operatorToken is `hagane operator-token <enterprise> [--out <file>]`:
// forge-operator's enterprise-owner bot and a new token for it, printed
// alone, to stdout or to --out (a Job's /dev/termination-log, which the
// operator reads and then deletes the Job).
func operatorToken(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("operator-token", flag.ContinueOnError)
	out := fs.String("out", "", "write the token to this file instead of stdout")
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		return errors.New("usage: hagane operator-token <enterprise> [--out <file>]")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: hagane operator-token <enterprise> [--out <file>]")
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	tok, err := store.MintOperatorToken(ctx, pool, args[0], time.Now().UTC())
	if err != nil {
		return err
	}
	if *out != "" {
		return os.WriteFile(*out, []byte(tok+"\n"), 0o600) // #nosec G703 -- the operator's -out file, written 0600
	}
	fmt.Println(tok)
	return nil
}

func enterpriseOwner(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("enterprise-owner", flag.ContinueOnError)
	remove := fs.Bool("remove", false, "make the user no longer an owner")
	if len(args) < 2 {
		return errors.New("usage: hagane enterprise-owner <enterprise> <login> [-remove]")
	}
	if err := fs.Parse(args[2:]); err != nil {
		return err
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := store.SetEnterpriseOwner(ctx, pool, args[0], args[1], !*remove, time.Now().UTC()); err != nil {
		return err
	}
	slog.Info("enterprise owners changed", "enterprise", args[0], "login", args[1], "owner", !*remove)
	return nil
}

// passkeysCmd is `hagane passkeys reset <enterprise> <login>`
// (docs/design/passkey-admin-approval.md §5).
func passkeysCmd(ctx context.Context, args []string) error {
	if len(args) != 3 || args[0] != "reset" {
		return errors.New("usage: hagane passkeys reset <enterprise> <login>")
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	n, err := store.ResetPasskeys(ctx, pool, args[1], args[2], time.Now().UTC())
	if err != nil {
		return err
	}
	slog.Info("passkeys reset", "enterprise", args[1], "login", args[2], "removed", n)
	return nil
}

func rotateKey(ctx context.Context, args []string) error {
	dsn, err := env("HAGANE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	seal, err := secrets.FromEnv()
	if err != nil {
		return err
	}
	retireAll := false
	if len(args) > 0 && args[len(args)-1] == "--retire-all" {
		retireAll, args = true, args[:len(args)-1]
	}
	is := issuer.New(pool, issuer.Options{Keys: issuerKeys(seal, pool)})
	var also *issuer.Issuer // ssf's second key: both rotate together
	switch {
	case len(args) == 1 && args[0] == "actions":
		is = actions.NewOIDCIssuer(pool, "", actionsKeys(seal, pool), nil)
	case len(args) == 1 && args[0] == "registry":
		is = issuer.New(pool, issuer.Options{Keys: registryKeys(seal, pool)})
	case len(args) == 1 && args[0] == "ssf":
		is = issuer.New(pool, issuer.Options{Keys: ssfSigningKeys(seal, pool)})
		// The ES384 key rotates too once a receiver uses it: until then it
		// may not have been made.
		var es384 bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM ssf_tx_receivers WHERE signing_alg = 'ES384')`).Scan(&es384); err != nil {
			return err
		}
		if es384 {
			also = issuer.New(pool, issuer.Options{Keys: ssfSigningKeysES384(seal, pool), Alg: jose.ES384})
		}
	case len(args) > 0:
		return errors.New("usage: hagane rotate-signing-key [actions|registry|ssf] [--retire-all]")
	}
	for _, k := range []*issuer.Issuer{is, also} {
		if k == nil {
			continue
		}
		if retireAll {
			if err := k.RetireAll(ctx); err != nil {
				return err
			}
			slog.Warn("retired every signing key but a new one: every token signed before no longer verifies once servers reload (within a minute)",
				"keys", k.Backend())
			continue
		}
		if err := k.Rotate(ctx); err != nil {
			return err
		}
		slog.Info("rotated the signing key; servers pick it up within a minute", "keys", k.Backend())
	}
	return nil
}

// issuerKeys is where the issuer's keys are: OpenBao Transit (the key
// HAGANE_BAO_ISSUER_KEY, default hagane-issuer) when the secret store is
// OpenBao, else signing_keys.
func issuerKeys(seal secrets.Sealer, pool *pgxpool.Pool) issuer.Keyring {
	if t, ok := seal.(*secrets.Transit); ok {
		return issuer.NewTransitKeys(t.Signer(os.Getenv("HAGANE_BAO_ISSUER_KEY")), pool, nil)
	}
	return issuer.NewDBKeys(pool, nil)
}

// actionsKeys are the Actions issuer's (RS256): OpenBao Transit's
// rsa-2048 key HAGANE_BAO_ACTIONS_KEY (default hagane-actions-oidc) when
// the secret store is OpenBao, else signing_keys's 'actions' (nil).
func actionsKeys(seal secrets.Sealer, pool *pgxpool.Pool) issuer.Keyring {
	t, ok := seal.(*secrets.Transit)
	if !ok {
		return nil
	}
	key := os.Getenv("HAGANE_BAO_ACTIONS_KEY")
	if key == "" {
		key = "hagane-actions-oidc"
	}
	return issuer.NewTransitKeysFor(t.RSASigner(key), pool, nil, issuer.PurposeActions, jose.RS256)
}

// registryKeys sign the door's tokens for the storage registry: OpenBao
// Transit's key HAGANE_BAO_REGISTRY_KEY (default hagane-registry) when the
// secret store is OpenBao, else signing_keys's 'registry'.
func registryKeys(seal secrets.Sealer, pool *pgxpool.Pool) issuer.Keyring {
	t, ok := seal.(*secrets.Transit)
	if !ok {
		return issuer.NewDBKeysFor(pool, nil, issuer.PurposeRegistry, jose.ES256)
	}
	key := os.Getenv("HAGANE_BAO_REGISTRY_KEY")
	if key == "" {
		key = "hagane-registry"
	}
	return issuer.NewTransitKeysFor(t.Signer(key), pool, nil, issuer.PurposeRegistry, jose.ES256)
}

// ssfSigningKeys sign the Shared Signals transmitter's SETs: OpenBao
// Transit's key HAGANE_BAO_SSF_KEY (default hagane-ssf) when the secret
// store is OpenBao, else signing_keys's 'ssf'.
func ssfSigningKeys(seal secrets.Sealer, pool *pgxpool.Pool) issuer.Keyring {
	t, ok := seal.(*secrets.Transit)
	if !ok {
		return issuer.NewDBKeysFor(pool, nil, issuer.PurposeSSF, jose.ES256)
	}
	key := os.Getenv("HAGANE_BAO_SSF_KEY")
	if key == "" {
		key = "hagane-ssf"
	}
	return issuer.NewTransitKeysFor(t.Signer(key), pool, nil, issuer.PurposeSSF, jose.ES256)
}

// ssfSigningKeysES384 sign the SETs of receivers that chose ES384:
// OpenBao Transit's ecdsa-p384 key HAGANE_BAO_SSF_ES384_KEY (default
// hagane-ssf-es384) when the secret store is OpenBao, else signing_keys's
// 'ssf-es384'.
func ssfSigningKeysES384(seal secrets.Sealer, pool *pgxpool.Pool) issuer.Keyring {
	t, ok := seal.(*secrets.Transit)
	if !ok {
		return issuer.NewDBKeysFor(pool, nil, issuer.PurposeSSFES384, jose.ES384)
	}
	key := os.Getenv("HAGANE_BAO_SSF_ES384_KEY")
	if key == "" {
		key = "hagane-ssf-es384"
	}
	return issuer.NewTransitKeysFor(t.P384Signer(key), pool, nil, issuer.PurposeSSFES384, jose.ES384)
}

// graphMetrics is the code graph's metrics (codeboard_), served with
// Hagane's by the operations listener once a part of the graph runs.
var graphMetrics = sync.OnceValue(func() *telemetry.Metrics {
	m := telemetry.NewEmbedded(tracing.Version())
	metrics.Include(m.Registry)
	return m
})

// graphQueue reports the embedding jobs the worker's role sees, as
// Codeboard's worker does (codeboard_jobs, _oldest_pending_age_seconds).
func graphQueue(m *telemetry.Metrics, pool *pgxpool.Pool) {
	q := graphpg.New(pool)
	m.RegisterQueue(func(ctx context.Context) (map[[2]string]float64, error) {
		rows, err := q.JobCounts(ctx)
		out := map[[2]string]float64{}
		for _, r := range rows {
			out[[2]string{r.Kind, r.Status}] = float64(r.Jobs)
		}
		return out, err
	}, func(ctx context.Context) (map[string]float64, error) {
		rows, err := q.OldestReadyJobAge(ctx)
		out := map[string]float64{}
		for _, r := range rows {
			out[r.Kind] = r.AgeSeconds
		}
		return out, err
	})
}

// openValkey connects to Valkey: state that every process shares, such
// as the rate limits' buckets, on HAGANE_VALKEY_URL, and the results
// cache on HAGANE_VALKEY_CACHE_URL, or on the first when that is unset.
// Either is nil without its URL. closeAll closes what was opened.
func openValkey(ctx context.Context) (state *cache.Cache, results *cache.Results, closeAll func(), err error) {
	max := cache.DefaultMaxValue
	if v := os.Getenv("HAGANE_CACHE_MAX_VALUE"); v != "" {
		if max, err = strconv.Atoi(v); err != nil || max <= 0 {
			return nil, nil, nil, fmt.Errorf("HAGANE_CACHE_MAX_VALUE %q isn't a number of bytes", v)
		}
	}
	state, err = cache.Open(ctx, cache.ConfigFromEnv())
	if err != nil {
		return nil, nil, nil, fmt.Errorf("HAGANE_VALKEY_URL: %w", err)
	}
	closeAll = func() {
		if state != nil {
			state.Close()
		}
	}
	cacheCfg := cache.ConfigFromEnvPrefix("HAGANE_VALKEY_CACHE")
	rc := state
	switch {
	case cacheCfg.URL != "":
		if rc, err = cache.Open(ctx, cacheCfg); err != nil {
			closeAll()
			return nil, nil, nil, fmt.Errorf("HAGANE_VALKEY_CACHE_URL: %w", err)
		}
		closeState := closeAll
		closeAll = func() { rc.Close(); closeState() }
		slog.Info("results cache: in valkey (HAGANE_VALKEY_CACHE_URL)", "max_value", max)
	case state != nil:
		slog.Info("results cache: in valkey (HAGANE_VALKEY_URL, shared with the rate limits)", "max_value", max)
	default:
		slog.Info("results cache: none (HAGANE_VALKEY_URL is unset)")
	}
	return state, cache.NewResults(rc, max), closeAll, nil
}

// rateLimits is the per-principal rate limits, their buckets shared in
// Valkey (state) when there is one, and kept in this process otherwise;
// HAGANE_RATE_LIMITS=off is none.
func rateLimits(state *cache.Cache) (*ratelimit.Limiter, error) {
	switch v := os.Getenv("HAGANE_RATE_LIMITS"); v {
	case "", "on":
	case "off":
		slog.Warn("rate limits: off (HAGANE_RATE_LIMITS)")
		return nil, nil
	default:
		return nil, fmt.Errorf("HAGANE_RATE_LIMITS is on or off, not %q", v)
	}
	if state == nil {
		slog.Info("rate limits: buckets in this process (HAGANE_VALKEY_URL is unset)")
		return ratelimit.New(nil), nil
	}
	slog.Info("rate limits: buckets in valkey")
	return ratelimit.New(state), nil
}

// serveMetrics serves /metrics, /healthz and /readyz on
// HAGANE_METRICS_LISTEN, when it is set; ready is the database answering.
func serveMetrics(ctx context.Context, pool *pgxpool.Pool) error {
	addr := os.Getenv("HAGANE_METRICS_LISTEN")
	if addr == "" {
		return nil
	}
	if err := metrics.Serve(ctx, addr, pool.Ping); err != nil {
		return fmt.Errorf("HAGANE_METRICS_LISTEN: %w", err)
	}
	return nil
}

func listenAddr() string {
	if a := os.Getenv("HAGANE_ADDR"); a != "" {
		return a
	}
	return "127.0.0.1:8080"
}

// baseURL is Hagane's external URL, which is also the issuer gitdb trusts.
func baseURL(addr string) string {
	if b := os.Getenv("HAGANE_BASE_URL"); b != "" {
		return strings.TrimRight(b, "/")
	}
	return "http://" + addr
}

// ipAllowlistCmd turns an org's IP allowlist off, or its enterprise's, as
// the schema owner, for an owner the list shuts out (the API refuses to
// shut its caller out, but an address changes).
func ipAllowlistCmd(ctx context.Context, args []string) error {
	if len(args) < 2 || len(args) > 3 || args[0] != "disable" {
		return errors.New("usage: hagane ip-allowlist disable <enterprise> [<org>]")
	}
	org := ""
	if len(args) == 3 {
		org = args[2]
	}
	dsn, err := env("HAGANE_MIGRATE_DATABASE_URL")
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	done, err := db.New(pool).DisableIPAllowlist(ctx, db.DisableIPAllowlistParams{Enterprise: args[1], OrgLogin: org})
	if err != nil {
		return err
	}
	if !done {
		return fmt.Errorf("no such enterprise or org: %s %s", args[1], org)
	}
	slog.Info("IP allowlist turned off", "enterprise", args[1], "org", org)
	return nil
}

// lfsDirect is whether git-lfs is sent to the blob store itself, by
// HAGANE_LFS_DIRECT and what the store is.
func lfsDirect(v string, blobs blobstore.Store) (bool, error) {
	s3, ok := blobs.(*blobstore.S3)
	switch v {
	case "off":
		return false, nil
	case "on":
		if !ok {
			return false, errors.New("HAGANE_LFS_DIRECT=on needs an s3:// HAGANE_BLOB_URL")
		}
		return true, nil
	case "":
		if ok && s3.MaybePrivate() {
			slog.Info("git lfs: files go through Hagane, as clients may not reach HAGANE_BLOB_S3_ENDPOINT; " +
				"set HAGANE_BLOB_S3_PUBLIC_ENDPOINT, or HAGANE_LFS_DIRECT to on or off")
		}
		return ok && !s3.MaybePrivate(), nil
	}
	return false, fmt.Errorf("HAGANE_LFS_DIRECT %q is neither on nor off", v)
}

// airgapped is HAGANE_AIRGAPPED=1: every public default is off
// (docs/design/shipping.md, §5).
func airgapped() bool { return os.Getenv("HAGANE_AIRGAPPED") == "1" }

// defaultActionsURL is where a step's uses: without a host is fetched:
// HAGANE_ACTIONS_DEFAULT_URL, else the cell itself when air-gapped, else
// GitHub.
func defaultActionsURL(base string) string {
	if u := os.Getenv("HAGANE_ACTIONS_DEFAULT_URL"); u != "" {
		return u
	}
	if airgapped() {
		return base
	}
	return "https://github.com"
}

// orgStorageQuotaEnv is HAGANE_ORG_STORAGE_QUOTA: 0 when unset.
func orgStorageQuotaEnv() (int64, error) {
	v := os.Getenv("HAGANE_ORG_STORAGE_QUOTA")
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("HAGANE_ORG_STORAGE_QUOTA %q isn't a number of bytes", v)
	}
	return n, nil
}

// graphProbe pings the code graph's database, once openGraph has opened it.
var graphProbe func(ctx context.Context) (string, error)

// healthOptions are what the health page probes: Valkey, the blob store
// and the code graph, each when the cell has it.
func healthOptions(valkey *cache.Cache, blobs blobstore.Store) server.HealthOptions {
	var o server.HealthOptions
	vk := server.HealthProbe{Name: "valkey"}
	if valkey != nil {
		vk.Probe = func(ctx context.Context) (string, error) { return "", valkey.Ping(ctx) }
	}
	s3 := server.HealthProbe{Name: "s3"}
	if blobs != nil {
		s3.Probe = func(ctx context.Context) (string, error) {
			// A key nobody writes: not found is the store answering.
			rc, err := blobs.Get(ctx, "health/probe")
			if err == nil {
				_ = rc.Close()
			} else if errors.Is(err, blobstore.ErrNotFound) {
				err = nil
			}
			return blobs.Name(), err
		}
	}
	graph := server.HealthProbe{Name: "graph", Pool: graphdb.RoleApp, Probe: graphProbe}
	o.Services = []server.HealthProbe{vk, s3, graph}
	return o
}

// spiffeHTTP fetches SPIFFE bundles: public addresses only, but for the
// hosts HAGANE_SPIFFE_PRIVATE_HOSTS names, or anywhere with
// HAGANE_SPIFFE_ALLOW_PRIVATE=1.
func spiffeHTTP() *http.Client {
	if os.Getenv("HAGANE_SPIFFE_ALLOW_PRIVATE") == "1" {
		return egress.Client(true, 15*time.Second)
	}
	return egress.ClientAllowingHosts(egress.Hosts(os.Getenv("HAGANE_SPIFFE_PRIVATE_HOSTS")), 15*time.Second)
}
