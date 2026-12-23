# The demo stack

`make demo` starts Hagane with everything it works with, in Docker, for
testing and demos. It runs PostgreSQL 18 (with pgvector and pgGraph, for
the code graph), a single-node gitdb (a node and a router), Hagane,
Keycloak to sign in with, and a forgejo-runner. It needs Docker with
Compose, and gitdb's source beside this repo, at `../gitdb`, since Hagane
builds against it. `HAGANE_DEMO_GITDB` names another path, such as from a
worktree.

```sh
make demo                # build and start; then open http://localhost:8090
make demo EMBEDDINGS=1   # also Ollama, for search by meaning
make demo-down           # stop (V=1 also drops its data, for a fresh start)
```

The first `make demo` builds the graph's PostgreSQL image, as
`make graph-db` does. That compiles pgGraph and takes about ten minutes,
once; Docker's build cache keeps it after that. `EMBEDDINGS=1` also
pulls Ollama's image, about 8.5 GB.

The stack and its files are in `deploy/compose/`. Its keys and passwords
are for development only: never put it on a network others can reach.

## What's in it

The fixture's data, with its repos in gitdb:

- Users: alice (who owns acme), bob (who writes to widgets), dave (an
  acme member with no repo role), and carol (in another enterprise). Their
  API tokens are `tok-alice`, `tok-bob`, and so on.
- Repos: acme/widgets (private), acme/site (public) and acme/handbook
  (internal). alice pushed each one's first commit, over git through
  Hagane, as anyone pushes.
- Actions: widgets has a CI workflow that runs on pushes to main, on pull
  requests, and when dispatched. It checks out the repo and keeps a cache
  in Hagane, so the second run restores what the first saved. The runner
  registered for all of acme. Jobs run in `node:24-bookworm` containers on
  your Docker.

## Signing in

Sign in at http://localhost:8090/login with Keycloak, as alice, bob or
dave. Each one's password is their login. They are acme's people, and
Keycloak is acme's IdP: Keycloak's user ids are the fixture's principal
ids, which Hagane links as each one's subject. Keycloak's admin console is
at http://localhost:8180/admin (admin / admin), in the realm `hagane`.

The session cookie is `Secure`. Chrome and Firefox keep a `Secure` cookie
on `http://localhost`; Safari may not, so use one of the others.

To skip signing in, start the stack with a fixture session, such as
`HAGANE_DEMO_SESSION=sess-alice make demo`. Then the door signs every
request in as that user. In either mode, a request that has its own
`Authorization` header is whoever that names.

## Trying it

The API, as anyone:

```sh
curl -H 'Authorization: Bearer tok-alice' localhost:8090/api/v1/repos/acme/widgets/actions/runs
```

git, with a git token Hagane signs:

```sh
t=$(curl -s -X POST -H 'Authorization: Bearer tok-bob' -H 'Content-Type: application/json' \
  -d '{}' localhost:8090/api/v1/user/git-tokens)
git clone "http://$(echo "$t" | jq -r .username):$(echo "$t" | jq -r .token)@localhost:8090/acme/widgets.git"
```

Or over SSH, at `localhost:2222`, with a key of yours. Add it under
your avatar's menu › SSH and GPG keys, or, as alice:

```sh
curl -X POST -H 'Cookie: __Host-session=sess-alice' -H 'Content-Type: application/json' \
  -d "{\"key\": \"$(cat ~/.ssh/id_ed25519.pub)\"}" localhost:8090/api/ui/user/ssh-keys
git clone ssh://git@localhost:2222/acme/widgets.git
```

A repo's admins add deploy keys under its Settings › Deploy keys.

A push to widgets' main, or a pull request, runs CI. So does a dispatch:

```sh
curl -X POST -H 'Authorization: Bearer tok-alice' -H 'Content-Type: application/json' \
  -d '{"ref":"main"}' localhost:8090/api/v1/repos/acme/widgets/actions/workflows/ci.yml/dispatches
```

## The code graph

Each push to a branch builds that branch's code graph, in Hagane. The
Graph tab shows it, and so does the API:

```sh
curl -H 'Authorization: Bearer tok-alice' localhost:8090/api/v1/repos/acme/widgets/graph/report
curl -H 'Authorization: Bearer tok-alice' 'localhost:8090/api/v1/repos/acme/widgets/graph/nodes?q=parse'
```

A graph needs code to be worth looking at: push some to a repo. A build
of a few thousand lines takes well under a second, and Hagane's log says
`graph: built`. `graph_builds`, in the `hagane` database, is the queue: a
build's row stays there only while it waits or retries, with its
`last_error`. Hub scores, communities and the report come a few seconds
after the build, from the analytics Hagane runs beside it. The seed
repos' first builds fail once while gitdb starts, and succeed on the
retry 30 seconds later.

Search by meaning needs an embedding model, so it's behind the
`embeddings` profile. `make demo EMBEDDINGS=1` adds Ollama, pulls
`nomic-embed-text` into it (about 270 MB) and registers it in the graph's
database. Then Hagane embeds each graph's symbols, on the CPU, and
these answer, most similar first:

```sh
curl -H 'Authorization: Bearer tok-alice' 'localhost:8090/api/v1/repos/acme/widgets/graph/search?q=retry+a+failed+job'
curl -H 'Authorization: Bearer tok-alice' 'localhost:8090/api/v1/search/code/semantic?q=retry+a+failed+job'
```

Ollama on Docker's CPU is slow. On a laptop it embeds a few symbols a
second, so a graph of 300 symbols takes several minutes. A search answers
from the symbols embedded so far. The `codeboard` database shows
progress: `code_node_embeddings` has a row per symbol embedded (files
aren't embedded), and `jobs` has the `embed_code` jobs. A query's own
embedding can take a few seconds too, so the stack gives it 20
(`HAGANE_EMBEDDING_QUERY_TIMEOUT`; Hagane's default is 2).

Without the profile they answer 503 `semantic_unavailable`.
`HAGANE_DEMO_EMBEDDING_MODEL` picks another Ollama model; make it one
`hagane graph add-model` knows, or the model has no dimensions.
Adding the profile to a stack that already has graphs embeds them too:
Hagane queues their jobs when it starts.

To rebuild Hagane after a change, run `make demo` again. Restarting
the `hagane` service on its own leaves the door, gitdb's router and the
runner, which share its network, cut off: then
`localhost:8090` answers nothing.

## The databases

PostgreSQL is on `localhost:55439` (user `postgres`, password `dev`),
with databases `hagane`, `gitdb`, `keycloak` and `codeboard`, the code
graph's. Hagane reads the graph as `graph_app`, runs analytics as
`graph_analytics` and embeds as `graph_worker` (each with password
`dev`). `HAGANE_DEMO_PORT`, `HAGANE_DEMO_KEYCLOAK_PORT`,
`HAGANE_DEMO_SSH_PORT` and `HAGANE_DEMO_PG_PORT` move the four ports. A data volume from before the stack moved to PostgreSQL 18 won't
start: `make demo-down V=1` drops it.

## How it fits together

Hagane's base URL is `http://localhost:8090`. It's the issuer gitdb
trusts for git tokens, and gitdb accepts a plain-http issuer only on
localhost. So every service that dials the base URL shares the hagane
service's network namespace, where localhost is Hagane. They are the
door, gitdb's router (which fetches the issuer's keys), the runner, and
the runner's job containers. Keycloak is there too, so its issuer URL is
the same for the browser and for Hagane. Both ports are published from
that namespace as themselves, since a sign-in redirects the browser to
those URLs. The router asks Hagane about every repo decision, over a unix
socket in a shared volume.

The first start runs one-shot services in order:

1. `setup-db`: migrations (the code graph's too), roles and keys.
   With the `embeddings` profile, `setup-embeddings` then pulls the
   model and registers it.
2. `setup-gitdb`: gitdb's root, Hagane's service account and issuer, and
   the acme org.
3. `seed`: the users and repos into gitdb, the first pushes, Keycloak as
   acme's IdP, and a runner token.

Hagane seeds the fixture into its empty database the first time it
serves. What the setup made is kept in the `state` volume, so a restart
skips what's done.
