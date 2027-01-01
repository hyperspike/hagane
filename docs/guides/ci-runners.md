# Actions: runners for Hagane's own CI

Hagane's CI (`.github/workflows/ci.yaml`, `policy.yaml` and `scan.yaml`) expects a GitHub
hosted runner: a full Ubuntu image with a Docker daemon. This page sets up forgejo-runner or
gitea-runner so those jobs can run on Hagane. It is part of [dogfooding](../dogfood.md).

**Status.** Every piece named here exists, and Hagane's tests register both runners and run jobs
with the `host` backend (`internal/actions/runners_test.go`). Nobody has run Hagane's whole CI on
such a runner yet. These are still open: label-triggered runs
([#23](https://github.com/hyperspike/hagane/issues/23)), the job token checking out gitdb
([#24](https://github.com/hyperspike/hagane/issues/24)), and the current action versions and
the v2 cache API ([#25](https://github.com/hyperspike/hagane/issues/25)).

## What the jobs need

From `ci.yaml`, `policy.yaml`, `scan.yaml`, the composite actions in `.github/actions/` and the
`Makefile` targets they call:

| Need | Why |
|---|---|
| bash, git, make, curl, tar, grep, awk | Every job runs `make` targets, and the setup actions download toolchains. |
| Internet access to go.dev, nodejs.org, proxy.golang.org and the npm registry | `actions/setup-go` reads the version from `go.mod` and downloads it. `actions/setup-node` installs Node 24. `npm ci` and Go modules come from their registries. |
| `node` on `PATH` | JavaScript actions (checkout, cache, setup-go, setup-node) run on it. |
| A C toolchain (gcc) | `make test-graph` runs `go test -race`. GitHub's image has gcc. Nobody has tried it without one. |
| The Docker CLI and the buildx plugin | `make test-db` and `make graph-db` run and `docker exec` containers. The `graph-db` action runs `docker/setup-buildx-action` and `docker/build-push-action`. `make check-alerts` runs promtool in a container, and scan.yaml's hadolint action is a Docker action. |
| A Docker daemon | The same targets start containers on it. |
| helm | The `chart` job runs `make chart-check`. |
| `free` (procps) and `df` | The `test` job logs memory and disk once a minute. |

trivy needs nothing in the image, because `aquasecurity/setup-trivy` downloads it. `jq` and
`gpg` are used only by `release.yaml` and `scripts/helm-index.sh`. Those stay on GitHub, so CI
doesn't need them.

## Where the Docker daemon is

The Makefile assumes the job and the daemon share a host:

- `make test-db` publishes PostgreSQL on `127.0.0.1:54330`, and `make graph-db` publishes the
  graph's database on `127.0.0.1:55432`. The tests reach both at `127.0.0.1`: `TEST_DSN`, and
  `TEST_DATABASE_URL` in ci.yaml.
- `make check-alerts` mounts `$(CURDIR)/deploy/observability` into a container, and the daemon
  resolves that path on its own filesystem.
- The containers have fixed names (`hagane-test-pg`, `hagane-graph-pg`). `make test-db` reuses
  one that already exists.

That leaves three setups:

1. **The host backend on a machine of its own. Use this one.** Use a VM or bare host with the
   tools above and Docker installed, and the runner label `ubuntu-latest:host`. The job runs on
   the host, so `127.0.0.1` and the mounted paths are the daemon's. Hagane's own runner tests
   use the host backend.
2. **The docker backend with the host's socket.** Set `container.docker_host: automount` and
   `container.network: host`, so that `127.0.0.1` in the job is the host's. The mount in
   `check-alerts` still resolves on the host, and the job's workspace isn't at that path there.
   Setting `workdir_parent` to a host directory mounted at the same path (`container.options`,
   `valid_volumes`) may fix that. Untested.
3. **Docker-in-Docker as a job service. It doesn't work with the Makefile as it is.** Ports
   published by a `docker:dind` service open inside that service's network namespace, not on
   the job's `127.0.0.1`, so the DSNs above can't reach them.

Run one job per machine (`runner.capacity: 1`), because the container names and ports are
fixed. Start each job on a fresh machine (a just-in-time runner, below), because on a reused one
the next job finds the last job's databases. A long-lived machine works, but its state carries
over between jobs.

## The runner's config

Generate the file with `forgejo-runner generate-config > config.yaml`, then change:

```yaml
runner:
  capacity: 1
  labels:
    - ubuntu-latest:host
  envs:
    # Hagane's cache, not the runner's own (see the cache guide). Keep the trailing slash.
    ACTIONS_CACHE_URL: https://hagane.example.com/api/actions/
cache:
  enabled: false
```

- **Labels.** A job's `runs-on: ubuntu-latest` matches a runner's label by the part before the
  `:`. With the docker backend, the part after it names the image, such as
  `ubuntu-latest:docker://ghcr.io/catthehacker/ubuntu:full-24.04` (a GitHub-like full image;
  untested here).
- **arm64.** ci.yaml, policy.yaml and scan.yaml run only on `ubuntu-latest`, on amd64. Only
  `release.yaml` asks for `ubuntu-24.04-arm`, and it stays on GitHub. If you add an arm64
  machine, label it `ubuntu-24.04-arm:host`. setup-go and setup-node download the right
  architecture themselves.
- **The cache.** `cache.enabled: false` and `ACTIONS_CACHE_URL` send `actions/cache` to Hagane,
  which decides what a run may restore (the [cache guide](actions-cache.md)). Hagane serves the
  v1 cache API only. CI uses `actions/cache@v6`, which nobody has tried against it
  ([#25](https://github.com/hyperspike/hagane/issues/25)). The `graph-db` action's BuildKit cache
  (`type=gha`) doesn't use this API at all. [The plan](../dogfood.md) moves it to
  `type=registry` on Hagane's registry.
- **Artifacts.** These are set on the Hagane server, not the runner: `HAGANE_BLOB_URL` names the
  store for both artifacts and cache entries (the [artifacts guide](actions-artifacts.md)). CI
  passes no artifacts between jobs today.
- **No secrets in `runner.envs`.** Every job that runner takes sees them, a fork's included.

## Registering it

A registration token for the repository, of class `standard`, valid for an hour by default and
a week at most (`createRepoRunnerToken`; `createOrgRunnerToken` at
`/orgs/{org}/actions/runners/registration-token` for the whole org):

```sh
hags api -X POST /repos/hyperspike/hagane/actions/runners/registration-token \
  -f class=standard -F expires_in=3600
```

Then, with forgejo-runner or gitea-runner (they take the same flags):

```sh
forgejo-runner register --no-interactive --instance https://hagane.example.com \
  --token "$TOKEN" --name ci-amd64-1 --labels ubuntu-latest:host
forgejo-runner --config config.yaml daemon
```

This is the same call Hagane's tests make. forgejo-runner 13 marks `register` as deprecated,
but it still works.

### One runner per job

To start each job on a fresh machine, make a just-in-time runner for it
(`createRepoJitRunner` or `createOrgJitRunner`, at `…/actions/runners/generate-jitconfig`).
That runner is ephemeral, takes one job and is removed afterwards. Its labels are fixed when
it's made. [Autoscaling runners](runner-autoscaling.md) covers demand, scale sets and the
`forgejo-runner one-job` and gitea-runner `.runner` steps. Pass `"class": "standard"` and
labels such as `["ubuntu-latest:host"]`.

## Standard, never agent

A runner has a class: `standard` runners take people's runs, and `agent` runners take only the
runs of bots and agents (`RunnerClass` in the spec). The trust table
(`internal/actions/trust.go`) decides which class each run gets. Any run caused by a principal of
kind `bot` or `agent` gets `agent` trust and `Class: "agent"`. It reads the default branch's
workflows, gets no secrets, holds a read-only token, and runs only on agent runners.

A runner with a Docker daemon must never be an agent-class runner:

- An agent runner is what confines an agent's code. forge-operator runs agent runners on
  gitea-runner's Kubernetes backend with Cilium FQDN egress rules
  ([architecture](../design/architecture.md) §5, item 2). The trusted-workflow policy then
  assumes a job can't leave that sandbox.
- A job that can reach a Docker daemon controls the host: it can start a privileged container,
  mount the host's filesystem, join the host's network past the egress rules, and read other
  jobs' workspaces and the runner's own credential.
- So register Docker-capable runners with `class: standard` only.

What runs on these runners, then:

- **Pushes to `main`** after a merge. The merge's pusher is the person who merged, so the run is
  trusted and standard.
- **Pull requests from a user-kind account.** The [repository settings](protecting-a-repo.md)
  offer option A for the sessions: a user account of their own, not a bot. Its same-repository
  pull requests are trusted runs and land here. Under option B, a bot's pull requests would be
  agent runs. They would then wait for an agent runner, and there isn't one with Docker. CI
  wouldn't run for them until Hagane can run named bots at trusted level (not built).
- **Forks' pull requests.** An untrusted fork's run waits for approval
  (`repo.actions.approve`) and then runs here with the fork's code. Read the change before you
  approve it.
