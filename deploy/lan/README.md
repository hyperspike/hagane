# Codeboard on a local network

`compose.yaml` runs Codeboard for the machines on one network. It is a single host
running Docker Compose with these services:

- **postgres:** PostgreSQL 18 with pgvector and pgGraph (`deploy/postgres`).
  It is not published.
- **app:** `serve` (MCP at `/mcp`, the portal at `/portal/`, Connect RPC at `/rpc`).
  It connects as the restricted `cb_app` login.
- **worker:** the embedding worker, as `cb_worker`.
- **graph:** the code graph worker, as `cb_graph`.
- **caddy:** HTTPS on ports 443 and 80 (80 redirects to 443), with certificates from
  Caddy's own local CA.

All three Codeboard services run from `codeboard-onnx:local` (`Dockerfile.onnx`).
That image embeds in process with bge-small-en-v1.5, so hybrid search needs no
Ollama or other model server. Each service loads the model, which takes roughly
250 MB of memory per service.

## Before you start

- Docker Engine with Compose v2, on Linux x86-64 or arm64. The first build downloads
  Go modules, onnxruntime (from PyPI) and the model (from Hugging Face), all checked
  by sha256. It also builds the PostgreSQL image, which takes several minutes.
- A name for the host that every client resolves, such as `codeboard.lan`. You can
  set it with a DNS record on your router, or with an `/etc/hosts` entry on each
  client. A LAN IP address also works; Caddy issues certificates for IPs too.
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
6. Starts everything.
7. Exports Caddy's root certificate to `.local/caddy-root.crt`.

Rerunning `setup.sh` is safe. It keeps `.local/env`, rebuilds, applies migrations
and restarts. Run it again after pulling new code.

To change the published ports or the bind address, set `CODEBOARD_HTTPS_PORT`,
`CODEBOARD_HTTP_PORT`, `CODEBOARD_BIND` or `CODEBOARD_METRICS_PORT` on the first
run. To change them later, edit `.local/env`. A non-443 HTTPS port becomes part of
`CODEBOARD_PUBLIC_URL`.

## Trust the certificate

Every client must trust `.local/caddy-root.crt`. The CA stays in the `caddy-data`
volume, so the certificate stays the same until that volume is deleted. Copy the
file to each client (it is public; the CA key never leaves the volume), then:

- **Linux (Debian/Ubuntu):** `sudo cp caddy-root.crt /usr/local/share/ca-certificates/codeboard.crt && sudo update-ca-certificates`.
- **Linux (Fedora):** `sudo trust anchor caddy-root.crt`.
- **Linux (Gentoo):** use the Debian/Ubuntu steps.
- **macOS:** `sudo security add-trusted-cert -d -r trustRoot -k /Library/Keychains/System.keychain caddy-root.crt`.
- **Windows:** `certutil -addstore -f Root caddy-root.crt` in an administrator prompt.
- **Node-based clients** (some MCP clients), which ignore the system store:
  `export NODE_EXTRA_CA_CERTS=/path/to/caddy-root.crt`.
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
./compose.sh logs -f app worker graph
./compose.sh run --rm operator jobs status     # owner credential, one-shot
./compose.sh down                              # stop, keep data
./setup.sh                                     # start again (or ./compose.sh up -d --wait)
curl -fsS http://127.0.0.1:9090/readyz         # from the host only
```

`./compose.sh down -v` deletes the database and Caddy's CA. Afterwards, `rm -r
.local` and run `setup.sh` again, and trust the new certificate.

## Security notes

- Only Caddy is published to the network. The operations listener (`/metrics`,
  `/healthz`, `/readyz`) binds to `127.0.0.1` on the host. PostgreSQL is reachable
  only on the compose network.
- The app trusts `X-Forwarded-For` only from Caddy's fixed address (`172.30.77.10`).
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
- **HTTPS:** HTTP/2 through Caddy worked with the exported root certificate, the
  portal login returned 200 and unauthenticated MCP returned 401.
- **MCP:** an authenticated `memory_create` succeeded. Its bge-small-en-v1.5 job
  succeeded in the worker.
- **Search:** `memory_search` ran in hybrid mode, with the vector retriever
  matching.
- **Rerun:** a second `setup.sh` applied migrations and kept the data.
