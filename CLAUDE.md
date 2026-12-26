# Hagane: notes for Claude sessions

Several Claude sessions work on this repo at once, each in its own worktree
under `.claude/worktrees/`, and they share one machine. Keep repo-wide edits
and `git add` scoped away from `.claude/` (stage explicit paths).

## Running the tests

- Run the Go tests with `make test`, not `go test ./...` by hand. It:
  - uses one long-lived PostgreSQL (`make test-db`, port 54330) shared by
    every run on the machine, instead of a container per package per run;
  - takes a machine-wide lock (`~/.cache/hagane-test.lock`), so only one
    `make test` runs at a time. While it waits it says so; let it wait.
    Concurrent full runs thrash the CPUs and Docker's memory, and each
    takes longer than waiting its turn would. A run of a few named tests
    (`-run`) adds little load: `TEST_LOCK=` runs it without waiting;
  - runs 4 packages at a time and 4 tests at a time in each
    (`TEST_P`, `TEST_PARALLEL`), with `-timeout 40m`;
  - sets `HAGANE_TEST_REQUIRE_PG=1`, so a missing database fails the run
    rather than skipping tests (a skip would be cached as a pass).
- Narrow it with `TEST_PKGS='./internal/server'` and pass extra flags with
  `TEST_ARGS='-run TestX -v'`. The shell sees `TEST_ARGS` again, so quote
  a regex inside it (`TEST_ARGS="-run 'TestA|TestB'"`), and write `$` as
  `$$`, because make expands it.
- Don't pass `-count=1`. Go's test cache reruns exactly the packages whose
  code, dependencies or test inputs changed, so after a rebase onto
  unrelated work most packages come straight from the cache. That is what
  makes "main moved, rerun the suite" cheap. Use `-count=1` only to chase a
  flaky test.
- `make test-db-reset` removes the shared database. Don't run it while
  another session's `make test` is running.
- `make test-pg` (every supported PostgreSQL major) and `make test-graph`
  (the code graph, on `make graph-db`) still run their own servers.

## Writing tests

- Start every top-level test with `t.Parallel()`. Each test gets its own
  database (`pgtest.Shared(t).NewDB(t)`, `servertest.New(t)`), so tests are
  independent; run serially, the server package spends most of its time
  waiting on PostgreSQL. Leave it out only for a test that changes
  process-wide state (`t.Setenv`, a package variable, the working
  directory, the default slog logger), and say why in a comment.
- Never assert on wall-clock time: the machine is usually busy with other
  sessions' work. To bound how much work something does, measure CPU time
  (`internal/refs`'s `cpuTime`) or count operations.
- Never use a fixed port: listen on `127.0.0.1:0`.

## Landing on main

`main` has no remote and isn't checked out anywhere. It moves only by
fast-forward (`git update-ref refs/heads/main <new> <old>`), only when the
user has said to land that work, and only after every other landing session
has confirmed a hold on main. Before landing: rebase onto main, recheck the
migration number against main and the other branches (goose refuses one
numbered below the database's version), `GOWORK=off make generate` with no
diff, `make lint`, `make web-check`, and `make test`.
