# The demo stack

`make demo` starts Hagane with everything it works with, in Docker, for
testing and demos. It runs PostgreSQL 18, a single-node gitdb (a node and
a router), Hagane, Keycloak to sign in with, and a forgejo-runner. It
needs Docker with Compose, and gitdb's source beside this repo, at
`../gitdb`, since Hagane builds against it.

```sh
make demo        # build and start; then open http://localhost:8090
make demo-down   # stop (V=1 also drops its data, for a fresh start)
```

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

A push to widgets' main, or a pull request, runs CI. So does a dispatch:

```sh
curl -X POST -H 'Authorization: Bearer tok-alice' -H 'Content-Type: application/json' \
  -d '{"ref":"main"}' localhost:8090/api/v1/repos/acme/widgets/actions/workflows/ci.yml/dispatches
```

PostgreSQL is on `localhost:55439` (user `postgres`, password `dev`),
with databases `hagane`, `gitdb` and `keycloak`. `HAGANE_DEMO_PORT`,
`HAGANE_DEMO_KEYCLOAK_PORT` and `HAGANE_DEMO_PG_PORT` move the three
ports. A data volume from before the stack moved to PostgreSQL 18 won't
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

1. `setup-db`: migrations, roles and keys.
2. `setup-gitdb`: gitdb's root, Hagane's service account and issuer, and
   the acme org.
3. `seed`: the users and repos into gitdb, the first pushes, Keycloak as
   acme's IdP, and a runner token.

Hagane seeds the fixture into its empty database the first time it
serves. What the setup made is kept in the `state` volume, so a restart
skips what's done.
