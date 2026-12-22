# Codeboard on a local network

`compose.yaml` runs Codeboard for the machines on one network. It is a single host
running Docker Compose with these services:

- **postgres:** PostgreSQL 18 with pgvector and pgGraph (`deploy/postgres`).
  It is not published.
- **app:** `serve` (MCP at `/mcp`, the portal at `/portal/`, Connect RPC at `/rpc`).
  It connects as the restricted `cb_app` login.
- **worker:** the embedding worker, as `cb_worker`.
- **graph:** the code graph worker, as `cb_graph`.
- **reference:** the reference worker, as `cb_reference`. It fetches the public
  dependencies of the repositories that turn on "Fetch dependencies" on the
  portal's Code graphs page (off by default; Go modules, crates, npm, PyPI, Maven and NuGet
  packages) into the reference tier, so the graph tools can step into them and
  advisory matching can reach the `reachable` level, and it imports OSV's
  advisories once a day. It is the only service that reaches the internet:
  the public registries, `sum.golang.org` and `osv-vulnerabilities`. Set
  `CODEBOARD_REFERENCE_FETCH=off` or `CODEBOARD_ADVISORIES=off` in `.local/env`
  to stop either.
- **proxy:** nginx, with HTTPS on port 443; port 80 redirects to it. Its
  certificate comes from a small local CA that `setup.sh` creates.

The four Go services each run with `GOMAXPROCS=4`, rather than one thread per
host CPU; set `CODEBOARD_GOMAXPROCS` in `.local/env` to change it.

All four Codeboard services run from `codeboard-onnx:local` (`Dockerfile.onnx`).
That image embeds in process with bge-small-en-v1.5, so hybrid search needs no
Ollama or other model server. `app`, `worker` and `graph` each load the model,
which takes roughly 250 MB of memory per service; `reference` embeds nothing.

## Before you start

- Docker Engine with Compose v2 and `openssl` on the host, on Linux x86-64 or arm64. The first build downloads
  Go modules, onnxruntime (from PyPI) and the model (from Hugging Face), all checked
  by sha256. It also builds the PostgreSQL image, which takes several minutes.
- A name for the host that every client resolves, such as `codeboard.lan`. You can
  set it with a DNS record on your router, or with an `/etc/hosts` entry on each
  client. A LAN IPv4 address also works.
- Ports 80 and 443 free on the host, and open in its firewall for the LAN.

## First start

```bash
cd deploy/lan
./setup.sh codeboard.lan            # optional: ORG (default lan) and OWNER name
```

`setup.sh` does the following:

1. Generates random database passwords into `.local/env`. That directory is
   git-ignored and the file is mode 600.
2. Builds the images and starts PostgreSQL.
3. Initializes the database once. This creates the organization, its `ORG/default`
   scope, the owner and a personal access token, all saved to
   `.local/bootstrap.txt`.
4. Creates the three runtime logins.
5. Registers bge-small-en-v1.5 and disables Ollama's `nomic-embed-text`, which the
   migrations register.
6. Issues the certificates (see "Certificates").
7. Starts everything.

Rerunning `setup.sh` is safe. It keeps `.local/env`, rebuilds, applies migrations
and restarts. Run it again after pulling new code.

To change the published ports or the bind address, set `CODEBOARD_HTTPS_PORT`,
`CODEBOARD_HTTP_PORT`, `CODEBOARD_BIND` or `CODEBOARD_METRICS_PORT` on the first
run. To change them later, edit `.local/env`. A non-443 HTTPS port becomes part of
`CODEBOARD_PUBLIC_URL`.

## Certificates

`setup.sh` acts as a small certificate authority:

- **`.local/codeboard-ca.crt`:** the CA certificate clients trust. It is valid for
  10 years.
- **`.local/ca.key`:** the CA's key (mode 600). It never leaves this host.
- **Name constraint:** the CA can only sign for your hostname. Even if its key
  leaked, a client that trusts it would reject certificates for any other site.
- **`.local/tls/`:** the server certificate and key that nginx uses. The certificate
  lasts 825 days, within the limit Apple clients accept.

Each run of `setup.sh` reissues the server certificate when it is within 30 days of
expiry or names another host, then reloads nginx. Run `setup.sh` again before it
expires, or from a monthly cron job; it prints the expiry date.

Changing the hostname makes a new CA, which every client must trust again. Back up
`.local/` (privately) along with the database.

## Trust the certificate

Clients must trust `.local/codeboard-ca.crt`. Copy the file to each client; it is
public.

### Per program (no system change)

Each of these adds the CA for that program only, on top of the normal trust store:

- **The `codeboard` client:** `export CODEBOARD_CA_FILE=/path/to/codeboard-ca.crt`,
  or set it in the `env` of its `.mcp.json` entry.
- **Claude Code and other Node-based clients:**
  `export NODE_EXTRA_CA_CERTS=/path/to/codeboard-ca.crt`. Set it in the shell that
  starts Claude Code.
- **curl:** `curl --cacert /path/to/codeboard-ca.crt https://codeboard.lan/...`.

The portal in a browser still needs the system store, or the browser's own
certificate settings.

### System-wide

To trust it for every program on a machine instead:

- **Linux (Debian/Ubuntu):** `sudo cp codeboard-ca.crt /usr/local/share/ca-certificates/codeboard.crt && sudo update-ca-certificates`.
- **Linux (Fedora):** `sudo trust anchor codeboard-ca.crt`.
- **Linux (Gentoo):** use the Debian/Ubuntu steps.
- **macOS:** `sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain codeboard-ca.crt`.
- **Windows:** `certutil -addstore -f Root codeboard-ca.crt` in an administrator prompt.
- **Node-based clients**, such as Claude Code, ignore the system store, so they
  still need `NODE_EXTRA_CA_CERTS` as above.
- **Firefox**, if it doesn't use the system store: Settings → Certificates → Import.

## Connect clients

The owner's token is in `.local/bootstrap.txt`, under "Personal access token". Use
it to sign in to `https://codeboard.lan/portal/`, then create a token for each
person or agent there rather than sharing the owner's. MCP clients connect to
`https://codeboard.lan/mcp` with `Authorization: Bearer <token>`. See
`docs/clients/` for each client.

## Operate

```bash
./compose.sh ps
./compose.sh logs -f app worker graph reference
./compose.sh run --rm operator jobs status     # owner credential, one-shot
./compose.sh down                              # stop, keep data
./setup.sh                                     # start again (or ./compose.sh up -d --wait)
curl -fsS http://127.0.0.1:9090/readyz         # from the host only
```

To upgrade, rerun `./setup.sh`: it rebuilds the image and applies migrations
before the containers restart. `./compose.sh up -d --build` alone skips the
migrations, and every Codeboard container then exits at startup with
"database schema is behind this binary" until you run
`./compose.sh run --rm -T operator migrate`.

Only `app` publishes its operations port. The workers log to stdout: when the
graph's analytics stay pending, `./compose.sh logs graph` shows why.

`./compose.sh down -v` deletes the database. Afterwards, `rm .local/bootstrap.txt`
before rerunning `setup.sh`, so it initializes the new database. The CA is kept.

## Security notes

- Only nginx is published to the network. The operations listener (`/metrics`,
  `/healthz`, `/readyz`) binds to `127.0.0.1` on the host. PostgreSQL is reachable
  only on the compose network.
- The app trusts `X-Forwarded-For` only from nginx's fixed address (`172.30.77.10`).
  If `172.30.77.0/24` collides with your LAN, change the subnet, the address and
  `CODEBOARD_TRUSTED_PROXIES` together in `compose.yaml`.
- Database connections inside the compose network use `sslmode=disable`. Traffic
  never leaves the host, but this differs from `docs/operations/deploy.md`, which
  requires TLS to a separate database server.
- **No backups are configured.** Before you rely on the data, set up
  `deploy/backup` (pgBackRest) or at least a regular
  `./compose.sh exec -T postgres pg_dump -U codeboard -Fc codeboard > backup.dump`.
  See `docs/operations/backup-restore.md`.

## Verified

On 2026-11-27, a throwaway stack ran on Docker 29.10 on Linux x86-64, using
`localhost` on loopback ports. Its own project name and state directory kept it
separate from a real stack. These checks passed:

- **Startup:** all five containers became healthy.
- **HTTPS:** HTTP/2 through nginx worked with `codeboard-ca.crt`, the portal login
  returned 200, unauthenticated MCP returned 401 and HTTP redirected to HTTPS with
  its port.
- **Name constraint:** a certificate the CA signed for `example.com` failed
  verification.
- **MCP:** an authenticated `memory_create` succeeded. Its bge-small-en-v1.5 job
  succeeded in the worker.
- **Search:** `memory_search` ran in hybrid mode, with the vector retriever
  matching.
- **Rerun:** a second `setup.sh` applied migrations, kept the data and kept the
  same server certificate.
