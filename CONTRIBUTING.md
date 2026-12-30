# Contributing to Hagane

Thanks for helping. Hagane is open source under the [Apache License 2.0](LICENSE).

## Before you start

- **The CLA.** Every contributor signs the [Hyperspike Contributor License Agreement](CLA.md) once. The CLA Assistant bot asks you to on your first pull request. Hyperspike runs Hagane as a hosted service as well as publishing it, and the CLA lets it include your contribution there. You keep the copyright in your work.
- **Security problems** go to security@hyperspike.io, not to an issue or a pull request. See [SECURITY.md](SECURITY.md).
- **Bigger changes:** open an issue first to agree the approach. A new API, a migration or a change to permissions is easier to land once its design is agreed. The design notes are in `docs/design/`.

## Building and testing

You need Go, Node.js, Docker (for the test database) and `make`. [AGENTS.md](AGENTS.md) describes the layout, the code generation and the conventions in full; it is written for coding agents, and it's just as useful to people.

- `make all` runs lint, codegen, the tests and the type checks.
- `make test` runs the Go tests on one shared PostgreSQL in Docker (`make test-db`). Narrow it with `TEST_PKGS='./internal/server'` and `TEST_ARGS='-run TestX -v'`.
- `make web-check` checks the SPA.
- After changing the spec (`spec/`) or a query (`internal/store/queries/`), run `make generate` and commit what it writes.

## What we look for

- **API first.** A new endpoint starts in `spec/`, with its permission, surface, agent policy and audit event; the server, client, SPA types and MCP tools are generated from it.
- **Tests.** Every top-level test starts with `t.Parallel()` and gets its own database. Don't assert on wall-clock time, and don't use fixed ports.
- **Migrations.** Add a new numbered file in `internal/store/migrations/`, above the highest number on `main`; never edit one that has landed.
- **No copied code.** Forgejo and Gitea are references for behaviour, not sources: don't copy their code, CSS, templates or locale files. Code taken from elsewhere needs a licence that allows it, its notice kept, and a mention in your pull request.
- **Commits** say what changed and why. Keep a pull request to one change.

## Licences of dependencies

A new Go module or npm package has its licence checked by `make check-notices`. GPL, LGPL, AGPL, SSPL and BUSL dependencies are refused. Run `UPDATE=1 make notices` once you've reviewed a new one.
