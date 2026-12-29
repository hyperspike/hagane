# The command line: hags

`hags` is Hagane's own CLI. You run it from a checkout. It works out the repository from the git remote on Hagane's host, or from `--repo owner/repo` or `HAGANE_REPO`.

```sh
echo "$TOKEN" | hags auth login --url https://hagane.example   # a personal access token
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
hags run list --branch main
hags run view 311                                    # exits 1 if the run failed
hags workflow lint                                   # the checkout's workflows, by Hagane's parser; exits 1 on an error
hags release create v1.4.0 --notes-file CHANGES.md --target main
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
- **Exit codes.** A failed request exits 1. `hags api` prints the error's body as it does any other answer.
- **Chat.** `chat read` and `chat send` take an issue's or pull request's number for its thread, or `--channel` with a channel's name or any conversation's id (from `chat list`).

## Shell completion

`hags completion bash|zsh|fish` prints a script that completes commands, subcommands and flags:

```sh
source <(hags completion bash)                       # in ~/.bashrc
source <(hags completion zsh)                        # in ~/.zshrc, after compinit
hags completion fish > ~/.config/fish/completions/hags.fish
```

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

`hags auth login` checks the token, then keeps it and the URL in the daemon's config file, `client.json`, mode 0600:

- on Linux, under `~/.config/hags/`;
- on macOS, under `~/Library/Application Support/hags/`.

A variable set in your shell wins over the kept one. `hags auth logout` forgets the kept token.
