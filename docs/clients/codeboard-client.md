# The Codeboard client in a coding session

`codeboard client run` runs beside a coding agent, in its repository. It does
two things:

- **Keeps the code graph current:** each commit's code graph goes to the
  Codeboard server, so the team's `graph_*` tools stay current.
- **Serves Codeboard's tools locally:** it runs an MCP server on stdio that
  forwards to the server. Graph and memory tools then default to this
  repository and branch.

Design and guarantees: [the client decision](../decisions/client.md).

## Setup

1. **Get a token.** It needs writer on the scope that owns the repository
   (`codeboard token create`, or the portal). Keep it in your environment,
   never in a committed file:

   ```bash
   export CODEBOARD_TOKEN='<token>'
   ```

2. **Add the client to the repository's `.mcp.json`.** Use the server's URL
   and the owning scope. The token is passed through from your environment.

   ```json
   {
     "mcpServers": {
       "codeboard": {
         "type": "stdio",
         "command": "codeboard",
         "args": ["client", "run"],
         "env": {
           "CODEBOARD_SERVER": "https://codeboard.example.com",
           "CODEBOARD_SCOPE": "acme/platform/payments",
           "CODEBOARD_TOKEN": "${CODEBOARD_TOKEN}"
         }
       }
     }
   }
   ```

   `CODEBOARD_REPO` names the repository on the server. It defaults to the
   repository directory's name, so set it when teammates' checkouts are named
   differently.

3. **Restart the session.** On start the client syncs the checked-out commit
   (a full extraction the first time) and then follows every commit,
   checkout, merge and rebase.

## Commands

| Command | Does |
| --- | --- |
| `codeboard client run` | MCP on stdio plus commit sync (for `.mcp.json`) |
| `codeboard client sync` | Sync the checked-out commit once and print the outcome |
| `codeboard client watch` | Commit sync only, in the foreground |
| `codeboard client mcp` | MCP on stdio only |
| `codeboard graph extract [--json]` | Extract locally and print it; sends nothing |

## What gets sent

- **Only committed code.** That's the checked-out commit's tree: never
  uncommitted edits, untracked or ignored files.
- **Only changes after the first sync.** Each later sync sends just the
  files whose extracted declarations changed.
- **Never detached `HEAD`.** Check out a branch to sync.
- **Never a newer graph from a teammate.** If a teammate's newer or rebased
  push already updated the branch's graph, the client leaves it alone until
  you have fetched past it. `codeboard_sync_status` (an MCP tool) and
  `codeboard client sync` report why.

## Troubleshooting

- **`CODEBOARD_TOKEN is not set`:** the MCP client did not pass your
  environment through; check the `env` block.
- **Sync skipped, "not an ancestor":** fetch and check out the latest commit
  of the branch.
- **Logs:** they go to stderr (the MCP client's server log); stdout carries
  MCP.
