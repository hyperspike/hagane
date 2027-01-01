# The command line: hags

`hags` is Hagane's own CLI. You run it from a checkout. It works out the repository from the git remote on Hagane's host, or from `--repo owner/repo` or `HAGANE_REPO`.

## Installing

`make cli-dist` builds `hags` and `hagsd` for Linux and macOS, on amd64 and arm64, into `dist/cli/<version>/`. The version is `HAGANE_RELEASE`, or `0.1.0-dev.<commit>` without one; `CLI_VERSION` overrides it. Nothing is uploaded. `SHA256SUMS` lists every file.

- **Homebrew.** `hags.rb` downloads its archive from `CLI_DIST_URL/<version>/`. The default URL is a placeholder: copy the directory to your own server and build with `CLI_DIST_URL` set to it, or install from the build itself. Homebrew installs formulae only from a tap, so put it in a local one:

  ```sh
  make cli-dist CLI_DIST_URL="file://$PWD/dist/cli"
  brew tap-new --no-git local/hags
  cp dist/cli/<version>/hags.rb "$(brew --repository local/hags)/Formula/"
  brew install local/hags/hags
  ```

  The formula also installs completions for bash, zsh and fish, from `hags completion`. `brew tap-new` turns on Homebrew's developer mode; `brew developer off` turns it off.
- **Debian, Ubuntu.** `sudo dpkg -i hags_<version>_amd64.deb` (or `_arm64`).
- **Fedora, RHEL.** `sudo rpm -i hags-<version>-1.x86_64.rpm` (or `.aarch64`). In both packages' names, a development version's `-` is `~`, which sorts it before the release.
- **A tarball.** `hags_<version>_<os>_<arch>.tar.gz` holds both binaries, with the licence and notices. Put `hags` and `hagsd` in one directory on your `PATH`.

The packages install `/usr/bin/hags` and `/usr/bin/hagsd`, and the licence and third-party notices in `/usr/share/doc/hags/`.

## Commands

```sh
hags auth login --url https://hagane.example                  # in a browser
echo "$TOKEN" | hags auth login --url https://hagane.example   # or a personal access token
hags issue list --label bug
hags issue create --title "Flaky login test" --body-file notes.md
hags issue view 42 --comments
hags issue comment 42 --body "Fixed in #57."
hags issue close 42 --reason completed
hags pr create --title "Fix the login test"         # the current branch, into the default branch
hags pr list --state all
hags pr view 57
hags pr checkout 57
hags pr merge 57 --method squash --delete-branch
hags pr checks                                       # the current branch's pull request's checks; exits 1 on a failure, 8 while one is pending
hags pr checks 57 --watch --required                 # wait for the checks the base branch's rules require
hags pr comment 57 --body-file reply.md
hags pr review 57 --approve                          # or --request-changes / --comment, with --body
hags pr edit 57 --title "Fix the login test" --add-label ready --remove-label wip --add-reviewer alice
hags pr diff 57 | git apply                          # or --name-only
hags issue evidence publish 42 "Rollout plan" --type plan --body-file plan.md   # a new version, or new evidence
hags pr evidence publish 57 "Test report" --body-file report.md                   # about the head, unless --commit
hags pr evidence list 57 --commit all                # outdated ones too
hags issue evidence view 42 "Rollout plan"           # its versions, and the latest
hags issue evidence download 42 "Rollout plan" --version 1
hags pr evidence publish 57 "Security review" --body-file review.md --sign   # signed by Hagane (a job's and an agent's always are)
hags pr evidence verify 57 "Security review"        # checked here, against the published key; exits 1 if it isn't
hags run list --branch main
hags run view 311                                    # exits 1 if the run failed
hags run view 311 --log-failed                       # its failed jobs' logs (--log for all, --job ID for one)
hags run rerun 311 --failed                          # its failed jobs again, as a new attempt (all of them without --failed)
hags workflow lint                                   # the checkout's workflows, by Hagane's parser; exits 1 on an error
hags release create v1.4.0 --notes-file CHANGES.md --target main
hags release create v1.4.0 --generate-notes dist/*.tar.gz SHA256SUMS   # notes from the pull requests merged since the last release, and files
hags release upload v1.4.0 SHA256SUMS --clobber      # add a file, replacing one of its name
hags release view v1.4.0
hags project list                                    # the repository owner's projects, or --owner LOGIN's
hags project view 3                                  # its items, in columns by Status (--field another)
hags project item-add 3 --issue 42 --field Status=Todo
hags project item-add 3 --title "Write it up"        # a draft
hags chat list                                       # your channels and direct conversations, with unread counts
hags chat read 42                                    # #42's chat thread, the newest 30 messages
hags chat send 42 --body "Looking now."
hags chat send --channel releases --body-file note.md   # a channel of the repository's org, or --org ORG's
hags wiki list
hags wiki view guides/Setup
hags wiki edit guides/Setup --file setup.md          # one commit to the wiki; --file - reads stdin
hags api /repos/{owner}/{repo}/labels                # any API path, as you
hags api -X POST /repos/{owner}/{repo}/branches -f name=spike -f from=main
```

- **JSON.** Lists and views take `--json`, which prints the API's own JSON.
- **Stdin.** A body or notes flag of `-` reads stdin, as does `api --input -`.
- **Exit codes.** A failed request exits 1. `hags api` prints the error's body as it does any other answer. `hags pr checks` exits 1 when a check failed and 8 while one is pending, as `gh pr checks` does; `hags run view` exits 1 when the run failed.
- **The current branch.** `pr view`, `merge`, `checks`, `comment`, `review`, `edit` and `diff` take a number or a pull request's URL; with neither, the current branch's open pull request.
- **Checks.** `pr checks` lists each context's latest status at the head, check runs without one, and the contexts the base branch's active `required_status_checks` rules name that nothing has reported yet (`expected`), then the pull request's merge blockers. `--required` keeps only the required ones. `--watch` looks again every `--interval` (10s) until none is pending, or, with `--fail-fast`, one fails. `--json` prints `{number, sha, checks, blockers}`.
- **Diffs.** `pr diff` prints the pull request's files against its merge base as `git diff` would, so `git apply` takes it. Hagane's diff doesn't carry file modes, so a new or deleted file is shown as mode 100644. A patch too big to send is named on stderr and left out.
- **Release files.** `release create TAG FILE...` makes the release a draft, adds the files and then publishes it (unless `--draft`), so no one sees it without them; if a file fails, the draft is left for you to fix or delete. `--generate-notes` appends Hagane's notes to any `--notes`, and titles the release with them when `--title` isn't given.
- **Chat.** `chat read` and `chat send` take an issue's or pull request's number for its thread, or `--channel` with a channel's name or any conversation's id (from `chat list`).

## Shell completion

`hags completion bash|zsh|fish` prints a script that completes commands, subcommands and flags:

```sh
source <(hags completion bash)                       # in ~/.bashrc
source <(hags completion zsh)                        # in ~/.zshrc, after compinit
hags completion fish > ~/.config/fish/completions/hags.fish
```

## Verifying evidence

`hags issue evidence verify` and `hags pr evidence verify NUMBER NAME [--version N]` check a signed version on your machine rather than asking Hagane whether it is signed. They download the version's bundle, its content and the keys Hagane publishes (`/.well-known/hagane/attestation-keys.pem`), and check:

- the bundle's DSSE signature, with one of those keys;
- that the statement's subject is the SHA-256 of the content as downloaded (for a link, of its URL);
- that the predicate (`https://hagane.dev/evidence/v1`) names this repository, issue or pull request, evidence, version and commit.

It then prints who wrote the version, for whom, and from which run, job or agent task, as Hagane's records had it. It exits 1 when any check fails, or the version isn't signed.

- `--key FILE` verifies with a key you hold (a PEM, one key or several), not the ones the server publishes now. Use it for evidence imported from another Hagane, which that Hagane's key signed, or to check against a key you fetched once and trust.
- `--bundle FILE` checks a bundle you saved (`hags api /repos/{owner}/{repo}/issues/42/artifacts/Review/versions/2/signature`).
- `--json` prints the statement and its predicate.

A signature proves which Hagane recorded the version and what it recorded about who wrote it. It doesn't prove that what the version says is true, and there is no trusted timestamp ([attestations](../design/attestations.md#8-what-it-does-not-prove)).

## hags and hagsd

`hags` is small. It hands each command to `hagsd`, this user's daemon, which keeps the connection to Hagane, your token and the local code graph. `hags` starts `hagsd` when it isn't running: `hagsd` next to `hags`, else the one on `PATH`, else `HAGSD_BIN`. The daemon exits after 30 minutes with nothing to do.

`hagsd` is the Codeboard client daemon under a new name (docs/codeboard/decisions/client-daemon.md). It listens on a socket only you can reach, and answers agent hosts too:

- `hags mcp` is what an agent host's MCP configuration launches. It serves Hagane's MCP tools, with the local index of the checkout, as `codeboard-shim` does.
- `hags hook-guard` is Claude Code's hook command.
- `hags daemon status|list|add|remove|stop` manages the daemon.
- `hags report`, `rules`, `diagram`, `check` and `findings` are the Codeboard client's CI commands, run by `hagsd`.

With `HAGS_DAEMON=off`, or when the daemon can't take a command (for one, while it restarts after an upgrade), `hags` runs it in a `hagsd` process of its own.

## Settings

| Variable | |
|---|---|
| `HAGANE_URL` | Hagane |
| `HAGANE_TOKEN` | a personal access token, or an agent's credential |
| `HAGANE_REPO` | `owner/repo`, when the remote doesn't say |
| `HAGANE_CA_FILE` | a PEM file of a private CA to trust |

## Signing in

`hags auth login` at a terminal signs in in a browser:

1. It shows a one-time code, like `BCDF-GHJK`, and opens Hagane's page `/device` with it. `--no-browser` only prints the address, for a machine you reach over SSH.
2. On the page, signed in, check that it shows the same code, the device's name and where it asked from, then approve. Approving may ask you to sign in again first, as creating a token does.
3. hags then has a token that acts as you. `--scopes repo:read,user:read` asks for less than everything you may do.

The token lives 8 hours, and hagsd renews it itself, with a refresh token used once each. A device stays signed in while it is used at least every 90 days, for at most a year. Your devices are in **Settings › Sessions**, where you can sign each out. They aren't in your API tokens. If a refresh token is ever used twice, someone else has a copy, so Hagane signs the device out.

With a token piped in, `hags auth login` checks it and keeps it instead. Either way it keeps the URL and the token in the daemon's config file, `client.json`, mode 0600:

- on Linux, under `~/.config/hags/`;
- on macOS, under `~/Library/Application Support/hags/`.

A variable set in your shell wins over the kept one. `hags auth logout` forgets the kept token, and signs a browser-signed-in device out at Hagane too.
