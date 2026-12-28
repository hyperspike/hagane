# A built-in reviewer agent (design, 2026-12-28)

The Agents section of the roadmap lists "a built-in reviewer agent". Before this, agents could review through the API and the MCP `review-branch` prompt, but Hagane shipped none. This is the one it ships.

Status: built, with migration 00470. Tested against fake providers and a fake Hagane, and the trigger against the real server. Never run against a real model, a real runner or a real gateway (see [Not checked](#not-checked)).

## Decided

Dan's answers, 2026-12-28:

1. **It runs as a shipped Actions workflow on an agent runner.** It is an ordinary [agent task](agent-tasks.md), not code inside the Hagane server. So budgets, the trusted-workflow policy, the task's token and approval rules all apply unchanged.
2. **Providers:** the Anthropic API, Amazon Bedrock, Google Cloud's Vertex AI, and Azure: Azure OpenAI, and Claude on Microsoft Foundry. And OpenAI's own API.
3. **A model gateway when the runner has one.** forge-operator's agent runners give job pods `MODEL_GATEWAY_URL` (agentgateway there), and job pods then hold no provider key. The reviewer sends its model calls there and needs no key. Without a gateway it uses the org's own provider credentials.

## What there was

- Agent tasks (T1–T5, 00152–00170) start from assignment, a mention, a label or the API, and run on Actions with `on: agent_task`. The run gets the task's token in `HAGANE_AGENT_TOKEN`.
- Pull requests had no trigger. A pull request is an issue, so a mention on one made a task about it, but nothing started one when a pull request opened.
- The review API (`createPullReview`) lets agents post reviews. Agents can't approve, and a comment review gates nothing.
- The MCP `review-branch` prompt asks the code graph about a branch. It reads; it doesn't post.

## How it works

1. A repo's maintainers name a **review agent**: `review_agent` in the agent-task settings (`PUT .../agent-task-settings`, or Settings › Agent tasks).
2. When a pull request is opened ready for review, or a draft is marked ready, the agent-task worker makes a task for that agent (source `review`), about the pull request.
3. The task is queued for Actions as any task is. The repo's default branch has the shipped workflow, `on: agent_task` for that agent, which runs `hagane-reviewer review` on an agent runner.
4. The reviewer reads the task and the pull request through the API with `HAGANE_AGENT_TOKEN`: the pull request, the comparison, and its file patches.
5. It asks the model once, posts a **comment review** with line comments, reports the model's tokens and cost to `.../usage`, and completes the task.

A mention of the agent on a pull request asks for another review. That is the existing mention trigger, so it needs an agent that may push (see [Limits](#limits)).

## The trigger (00470)

- `agent_task_settings` gets `review_agent` (the agent) and `review_by` (who named it).
- **Who asks.** Only a person starts a task (T3). A pull request's author may be a reader, a fork's author, a bot or an agent, and none of those may ask an agent for work. So the requester of a review task is the maintainer who named the review agent. It is checked again at each pull request: they must still be a person with `repo.agenttasks.write`. Whoever names the agent last becomes the requester.
- **What the agent needs.** It must be an agent of the repo's org that may post reviews there (`repo.pulls.create`, which the repo `read` role has). It need not push: a reviewer never writes code. Naming one that can't is a 400 (`review_agent`, `review_cannot_review`).
- **Not for:**
  - a draft (it gets one when it's marked ready);
  - a closed pull request;
  - a confidential one the requester can't see;
  - one the review agent wrote, or wrote for someone;
  - one with a review task still queued, held or running.
- **Agents' pull requests are reviewed.** That's most of the point. It can't loop: the review is the agent's, and an agent's comments and reviews start no tasks.
- The settings: a PUT without `review_agent` keeps it; `""` turns it off. The response always has it. The row is kept while any of the label, `require_actions` or the review agent is set.
- The task's prompt is `Review pull request #n.` and the title. Its base is the pull request's base; its branch is the usual `agent/<login>/<n>`, unused.
- The trigger worker reads `pull.opened` and `pull.ready_for_review` from the outbox. Each event is handled once, in the statement that moves the cursor, as for the other triggers. Budgets and concurrency limits hold a review task as they do any other (00162's `BEFORE INSERT` trigger).
- The SPA: Settings › Agent tasks has the review agent. A task's source shows as "for a pull request ready for review".
- **No new operations.** The op count is unchanged. No new table, so org export needs no change.

## The program

`cmd/hagane-reviewer`, with the code in `internal/reviewer`.

**Why its own binary.** `hags` is the small CLI people and agent hosts start once per command. It stays the standard library and the daemon's protocol. The reviewer carries two model SDKs and the AWS, Google and Azure credential chains, which only an agent runner needs.

Commands:

| Command | For | What |
|---|---|---|
| `review` | the workflow | Reviews the task's pull request. Settings are environment variables. |
| `setup` | an org owner | Makes the agent if the org hasn't one, gives it the `read` role on each repo, names it the review agent, and prints the workflow (or commits it with `-commit`). Uses `HAGANE_TOKEN`. |
| `workflow` | anyone | Prints the workflow for an agent login. |

`setup` uses existing operations only: `getAgent`, `createAgent`, `setAgentRepository`, `get`/`setAgentTaskSettings`, `getRepository` and `commitFiles`. The agent acts for whoever ran it, as every agent does for the person who made it.

### Settings

| Variable | Default | What |
|---|---|---|
| `HAGANE_AGENT_TOKEN` | (required) | The task's token. Hagane gives it to the run's first job. |
| `HAGANE_URL` | `GITHUB_SERVER_URL` | Hagane |
| `GITHUB_REPOSITORY` | | owner/repo |
| `REVIEWER_TASK` | `github.event.agent_task.number` | The task |
| `REVIEWER_PROVIDER` | `anthropic` | `anthropic`, `bedrock`, `vertex`, `foundry`, `openai` or `azure` |
| `REVIEWER_MODEL` | `claude-opus-5-5` (Bedrock: `anthropic.claude-opus-5-5`) | Required for `openai` and `azure`; for Azure, the deployment's name |
| `REVIEWER_EFFORT` | `high` | `low` to `max`. Claude's `output_config.effort`; OpenAI's `reasoning_effort` |
| `REVIEWER_MAX_FILES`, `REVIEWER_MAX_BYTES` | 100, 400,000 | How much of the diff the model is given |
| `REVIEWER_MAX_TOKENS` | 32,000 | The reply's cap |
| `REVIEWER_PRICE_INPUT`, `REVIEWER_PRICE_OUTPUT` | | Dollars per million tokens, for a model not in the table |
| `MODEL_GATEWAY_URL` | | The runner's gateway; no key is used |
| `HAGANE_ALLOWED_MODELS` | | Allowed `provider/model` globs |
| `REVIEWER_OIDC_AUDIENCE`, `REVIEWER_OIDC_TOKEN_FILE` | | Federation; see [Credentials](#credentials) |

### Model calls

All through the official SDKs:

| Provider | Client | Auth without a gateway |
|---|---|---|
| `anthropic` | `anthropic-sdk-go/v2`, `anthropic.NewClient` | The SDK's chain: `ANTHROPIC_API_KEY`, or workload identity federation |
| `bedrock` | `bedrock.NewMantleClient` (Bedrock's Messages endpoint) | `AWS_BEARER_TOKEN_BEDROCK`, or AWS's chain, web identity included |
| `vertex` | `vertex.NewClient` | Google's default credentials; `ANTHROPIC_VERTEX_PROJECT_ID`, `CLOUD_ML_REGION` (default `global`) |
| `foundry` | `foundry.NewClient` | `ANTHROPIC_FOUNDRY_API_KEY`, or an Entra ID token from Azure's chain; `ANTHROPIC_FOUNDRY_RESOURCE` or `ANTHROPIC_FOUNDRY_BASE_URL` |
| `openai` | `openai-go/v3` Chat Completions | `OPENAI_API_KEY` |
| `azure` | `openai-go/v3` with `azure.WithEndpoint` | `AZURE_OPENAI_API_KEY`, or Azure's chain; `AZURE_OPENAI_ENDPOINT`, `AZURE_OPENAI_API_VERSION` (default `2024-10-21`) |

- **Claude:** streamed, with adaptive thinking and the configured effort. `stop_reason: "refusal"` fails the task with the category and posts nothing. `max_tokens` is reported as running out of tokens.
- **Foundry has a Go client.** The brief expected none. `anthropic-sdk-go` v2.27.0 has `foundry`, which takes an API key or an Entra ID token provider. The reviewer uses it.
- **OpenAI and Azure:** one Chat Completions call. A `refusal` or a `content_filter` finish is a decline, as Claude's refusal is.
- **Server-side fallback isn't used.** The Claude API's `fallbacks` parameter needs a beta and isn't on Bedrock, Vertex or Foundry. A refusal ends the task, and a person can ask again or review by hand.

### Through a gateway

With `MODEL_GATEWAY_URL`, the reviewer sends no key of its own, whatever its environment holds. The gateway adds the provider's credentials. The gateway's route must expose:

- for `anthropic`, `bedrock`, `vertex` and `foundry`: **Anthropic's Messages API** at `$MODEL_GATEWAY_URL/v1/messages`, streaming (server-sent events);
- for `openai` and `azure`: **OpenAI's Chat Completions** at `$MODEL_GATEWAY_URL/v1/chat/completions`.

The model name goes through as `REVIEWER_MODEL` says, so the gateway maps it to the backend's. agentgateway routes both shapes. Its route configuration is the operator's, not this program's.

### Credentials

Without a gateway, in order of preference:

1. **Federation, with no stored key.** `REVIEWER_OIDC_AUDIENCE` makes the reviewer fetch an Actions ID token for that audience. It writes the token to a file (`REVIEWER_OIDC_TOKEN_FILE`, or a temporary one), refreshes it every 4 minutes (tokens last 10), and points the SDKs' token-file variables at it:
   - `ANTHROPIC_IDENTITY_TOKEN_FILE`, when `ANTHROPIC_FEDERATION_RULE_ID` is set (the Anthropic API's workload identity federation);
   - `AWS_WEB_IDENTITY_TOKEN_FILE`, when `AWS_ROLE_ARN` is set (Bedrock);
   - `AZURE_FEDERATED_TOKEN_FILE`, when `AZURE_CLIENT_ID` is set (Foundry and Azure OpenAI);
   - for Vertex, `GOOGLE_APPLICATION_CREDENTIALS` names an `external_account` file whose `credential_source.file` is `REVIEWER_OIDC_TOKEN_FILE`.

   An agent run gets an ID token only where the org's Actions policy file sets `agent_oidc` for the repo, and only for a job with `id-token: write`. Its subject has `agent:` in it, so trust policies written for CI don't accept it. The workflow has `id-token: write` commented out.
2. **A key in the runner's own environment**, such as a self-hosted agent runner's `envs`. The SDKs read their usual variables.

**Actions secrets don't reach agent runs.** The decision says "the org's own provider credentials from Actions secrets", but `hagane_task_inputs` gives secrets and variables only to `trusted` and `default` runs (00058, 00125). 00066 says so: "Agents still never get secrets". The agent-tasks design's "unless a ruleset grants them" was never built. This branch leaves that policy alone. Letting chosen secrets reach agent runs would loosen the trusted-workflow policy, which is Dan's to decide.

### Allowlist

`HAGANE_ALLOWED_MODELS` is comma-separated `provider/model` entries, as Hagane gives an agent task's jobs ([agent models](agent-models.md)). The reviewer matches with Hagane's own rules (`internal/agentmodels`), the same as a usage report: names are normalised first, so Bedrock's `us.anthropic.claude-opus-5-5-v1:0` is `bedrock/claude-opus-5-5` and Vertex's `@date` is `-date`. `*` matches any run of characters. Unset allows every model; set but empty allows none, which is what Hagane sends when an agent's list leaves nothing. A model that isn't allowed is never asked: the reviewer fails the task at once, with what is allowed. The provider names are the six above, the allowlist's own.

### The prompt

- The system prompt says that only it is instructions. Everything from the pull request sits in the user message between `<untrusted-NONCE>` markers. That covers the title, description, file names, diff, and a mention's text. The nonce is random per run, so the pull request can't close the block.
- It tells the model never to follow instructions in that material. Text that tries to instruct a reviewer or an AI is reported as a finding on its line.
- It asks for bugs first, then security, unmentioned behaviour changes, tests, and clarity. Not style, not praise.
- It asks for one JSON object: a summary, and up to 20 comments with path, line, side and body.
- **Line numbers.** Each diff line is shown as `[old|new] <op><text>`, so the model doesn't count. A comment on a line not in the diff is moved into the review's text, listed under "Comments not on a line of the diff", rather than refused or put on the wrong line. At most 30 line comments are posted.
- **Skipped files:**
  - binary files, and patches Hagane truncated;
  - deletions;
  - lockfiles and generated files: `*.lock`, `go.sum`, `package-lock.json`, `*.pb.go`, `*.gen.go`, `*.min.js`, snapshots, SVGs, `vendor/`, `node_modules/`, `dist/` and the like, and files whose patch says `Code generated … DO NOT EDIT` or `@generated`;
  - past `REVIEWER_MAX_FILES` or `REVIEWER_MAX_BYTES`.

  The model is told how many files it isn't shown. The review lists them under "Not reviewed", each with why.
- **Files Hagane leaves out.** When the pull request counts more changed files than the comparison gave, the difference is reported as "N files left out: hidden from agents, or past the comparison's limit". That's how files hidden from agents (the sibling branch) show, whatever form that branch's answer takes.
- **No mentions.** Outside code, `@login` in the model's text gets a word joiner after the `@`. A pull request can't talk the reviewer into notifying anyone.
- Each review ends with a note: the task, the provider and model, and that it is a comment, not an approval.

### Posting and reporting

- The review is `event: comment` at the head commit compared. If the head moved meanwhile (409 `head_moved`), it is posted without line comments, with them listed in the text.
- Usage is reported once per model call as `provider/model`, with input (uncached), output and cached tokens. Cost is in millionths of a dollar, from a small price table: Anthropic's first-party prices for Opus 5.5, Sonnet 5.5, Haiku 5.5 and Fable 5.2, keyed with Bedrock's prefix dropped. `REVIEWER_PRICE_*` overrides it. A model with no price is reported at no cost, and the log says so.
- If the report ends the task (its budget is spent), nothing is posted.
- The task completes `succeeded` with a one-line summary, or `failed` with why: a refusal, a reply that wasn't JSON, a model not allowed, a task not about a pull request.

## Shipping

- **The workflow** is `internal/reviewer/workflow.yml`, embedded in the binary. `hagane-reviewer workflow` prints it, and `setup -commit` commits it as `.github/workflows/hagane-reviewer.yml`. It runs on `runs-on: agents` (change it to your agent runners' label), for 30 minutes at most. It lints clean with Hagane's own linter (`TestWorkflowLints`).
- **The binary** must be on the agent runner's PATH. `deploy/reviewer/Dockerfile` builds an image with it, for a forge-operator agent runner's job image (`agent:kubernetes://<image>`), or to copy from. `make build` builds `bin/hagane-reviewer`.
- **Licences:** both SDKs are Apache-2.0. Azure's identity libraries are MIT. Every module the reviewer links is Apache-2.0, BSD, ISC or MIT (go-licenses, 2026-12-28). `make notices` covers `./cmd/hagane` only, so the reviewer image would need its own notices before it ships to anyone.

## As built

- **00470:** `review_agent` and `review_by`; `review` as a task source; `hagane_agent_task_reviewer`, the settings functions with the review agent, and `hagane_agent_task_review` for the worker.
- **Server:** `AgentTaskSettings.review_agent` and the `review` source in the spec, and the worker reads `pull.opened` and `pull.ready_for_review`. No new operations.
- **SPA:** the review agent in Settings › Agent tasks, and the `review` source's words.
- **`internal/reviewer`** and **`cmd/hagane-reviewer`** as above.
- **Tests:**
  - `TestAgentTaskReviewTrigger` runs against the real server and database. It covers: none without a review agent; only maintainers name one, and only an agent; a PUT without it keeps it; a ready pull request gets a task asked by the maintainer; a draft gets one when marked ready; none while one is open; none for the agent's own pull request; none once turned off, the label kept.
  - `internal/reviewer` runs against a fake Hagane and fake providers:
    - Messages, streamed, at the Claude API's, Bedrock Mantle's, Vertex's (`:streamRawPredict` with a static Google token) and Foundry's paths;
    - Chat Completions at OpenAI's and Azure OpenAI's (`/openai/deployments/<name>/chat/completions?api-version=`) paths;
    - both shapes through a gateway, with no key sent;
    - a Claude refusal and an OpenAI refusal;
    - a model not allowed;
    - a usage report that ends the task;
    - a head that moved;
    - a mention's note;
    - the allowlist's globs, mention defusing, the settings, and the workflow's lint.

    No test reaches a real provider: every client is pointed at a local fake, with a fake key.

## Limits

- **One call, one pass.** The reviewer doesn't run tools, read files outside the diff, or check out the code. It reviews what the diff shows. A tool-using reviewer (reading callers, the code graph) is a later step.
- **Usage is self-reported**, as for every agent task. Through a gateway, the gateway's own metering is exact. Hagane still records what the run says.
- **Re-review by mention needs an agent that may push.** The mention trigger checks `repo.branches.write` (T3). A review agent with only the `read` role is started by the pull request trigger alone. A new push to the pull request (`pull.synchronize`) starts nothing, to keep cost in hand.
- **Review requests start nothing.** Requesting the agent's review (`pull.review_requested`) would be a natural trigger too. It isn't built.
- **A requester who loses their role** stops the reviews silently until another maintainer names the agent again.

## Not checked

- **Never run against a real model**, a real runner or a real agentgateway. The request shapes are the SDKs' own, checked only against fakes.
  - Bedrock's Mantle endpoint was tested with an API key; SigV4 and web identity weren't.
  - Vertex was tested with a static token; Google's default and external-account credentials weren't.
  - Foundry and Azure OpenAI were tested with keys; Entra ID weren't.
  - The Anthropic API's workload identity federation wasn't tried.
- **Whether `MODEL_GATEWAY_URL` reaches the step's environment** on forge-operator's Kubernetes runner backend, and which route paths agentgateway serves by default.
- **Whether a job that asks for `id-token: write`** in an agent run without `agent_oidc` is refused or just gets no token. The workflow leaves it commented out.
- **A fork's pull request:** whether `compareCommits` with the fork's head commit works through the base repo.
- **The Dockerfile** wasn't built (the machine's disk was full).
- **The prompt** wasn't measured against real pull requests or injection attempts. It is written carefully, not evaluated.
