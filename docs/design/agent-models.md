# Allowlists of models and providers (design, 2026-12-28)

A roadmap row of the Agents section. An org's owners say which models its agent tasks may use, and from which providers. An agent's list can narrow the org's for that agent. Hagane enforces the list where it can see a model, and hands it to the model gateway, which sees every call.

Status: built (00450). See [As built](#as-built) and [Not checked](#not-checked).

## What there was

- Agent tasks report what they spent, per model, with `POST .../agent-tasks/{number}/usage` ([agent tasks](agent-tasks.md#reporting)). The model is a free string.
- Usage is self-reported: there is no model gateway in Hagane ([Limits](agent-tasks.md#limits)).
- forge-operator's agent Runners already route model calls through a gateway: `spec.agent.egress.modelGateway` names its Service, job pods get its URL as `MODEL_GATEWAY_URL`, can reach only it, and never see a provider key. Its design plans for agentgateway to check each job's Actions OIDC token against the forge's JWKS.

## Decided

Dan's answers, 2026-12-28:

1. **No model gateway in Hagane.** Integrate with agentgateway, which forge-operator already supports. Hagane says what's allowed; the gateway enforces it on every call.
2. **Providers:** the Anthropic API, Amazon Bedrock, OpenAI, Google Cloud (Vertex AI) and Azure (Azure OpenAI and Foundry).
   Foundry is its own provider name, `foundry`, apart from Azure OpenAI's `azure`: Claude on Foundry speaks Anthropic's API, and the shipped reviewer agent names them so.

And in building it:

3. **Entries are `provider/model`**, `*` a run of any characters: `anthropic/claude-*`, `bedrock/claude-sonnet-4-5*`, `*/gpt-4.1`. Providers are `anthropic`, `bedrock`, `vertex`, `foundry`, `openai` and `azure`, or `*` for any. They are the names the shipped reviewer agent uses.
4. **An empty org list allows everything**, so nothing changes for an org until its owners set one.
5. **An agent's list only narrows.** Each of its entries must be within one of the org's when it's set. If the org's list later shrinks, the agent's entries outside it stop counting.
6. **A report naming a model outside the list ends the task**, as one over a budget does: `failed` with reason `model`, token revoked, run cancelled. Its cost still counts, since it was spent.
7. **The job is told the list**, in `HAGANE_ALLOWED_MODELS` and in the OIDC token Hagane issues to it. The token's `sub` doesn't change.

## Names

A model's name is normalised before it is matched, and so is each entry when it's set. The rules (`internal/agentmodels`):

- Lowercase, trimmed.
- **The provider** is what comes before the first `/`. Other names for the six resolve to them:
  - `aws`, `amazon`, `amazon-bedrock` and `aws-bedrock` are `bedrock`;
  - `google`, `gcp`, `vertex-ai`, `vertexai`, `google-vertex` and `gemini` are `vertex`;
  - `azure-openai`, `azureopenai` and `azure-ai` are `azure`;
  - `azure-foundry`, `azure-ai-foundry` and `microsoft-foundry` are `foundry`;
  - `claude` is `anthropic`.
  An unknown provider is refused.
- **Bedrock's model IDs** lose their cross-region prefix (`us.`, `eu.`, `apac.`, `global.`, `us-gov.`, `jp.`, `au.`, `ca.`), their maker's prefix (`anthropic.`, `amazon.`, `meta.`, `mistral.`, `cohere.`, `ai21.`, `deepseek.`, `openai.`, `qwen.`, `writer.`, `stability.`, `twelvelabs.`, `luma.`) and their `-vN:M` version. `us.anthropic.claude-sonnet-4-5-20250929-v1:0` is `bedrock/claude-sonnet-4-5-20250929`: the Anthropic API's own name.
- **Vertex's `@date`** becomes `-date`, and any other `@version` is dropped. `claude-sonnet-4-5@20250929` is `vertex/claude-sonnet-4-5-20250929`.
- **A name without a provider** is Bedrock's when it has Bedrock's shape (a maker's prefix), Vertex's when it has an `@`, and otherwise has none. One with none (`gpt-4.1`) matches only an entry whose provider is `*`. So agents should report `provider/model`.
- A model is letters, digits and `. _ : -`. A reported name that isn't, once normalised, matches nothing.

Dated snapshots aren't folded into their family: `anthropic/claude-sonnet-4-5` doesn't allow `claude-sonnet-4-5-20250929`. Write `anthropic/claude-sonnet-4-5*` for both.

## As built

- **00450:** `agent_model_allowlists` (per org) and `agent_model_narrowing` (per agent), RLS on and no policies, reached only through `hagane_*` functions. Matching is in the store (`hagane_agent_model_match`: the provider, or `*`, and the model as `LIKE` with `*` as `%`), the same rule as `agentmodels.Match` in Go.
- **The org's list:** `GET`/`PUT /orgs/{org}/agent-models` (`getAgentModels`, `setAgentModels`), under the new `org.agentmodels.read`/`.write` (owners, and the `org:agents` scope). Agents may read, not set. Setting is audited as `agenttask.models.updated`, with the list before and after. At most 100 entries. An empty list removes it.
- **An agent's list:** `models` on `updateAgent`, for whoever manages the agent, shown on `getAgent`. Absent keeps it, `[]` removes it. An entry not within the org's list is a 400 naming it. Within means: read as a model's name, an org entry matches it. So `anthropic/claude-sonnet-*` is within `anthropic/claude-*`, but `anthropic/*` and `*/claude-*` aren't.
- **A task's list** is the agent's entries that are within the org's list, or the org's when the agent has none, or the agent's when the org has none. When neither has one, every model is allowed.
- **The usage report** normalises the model. Where a list applies and the model isn't in it, the report is counted, then:
  - the task becomes `failed`, reason `model`, its token is revoked and its Actions run cancelled;
  - the response is `200` with the ended task, as for a budget, so the report's records persist;
  - the store audits `agenttask.model` (the name as given, normalised, and the list), and the request's own `agenttask.usage` record says `model_refused`;
  - `hagane_agent_task_model_refused_total` counts it, with the alert `HaganeAgentTasksModelRefused`.
  The usage is kept under the name as given, as before. Where no list applies, nothing changes, names that can't be normalised included.
- **The job's environment:** every job of an agent task's run gets `HAGANE_ALLOWED_MODELS` in its workflow-level `env`, written into the job's payload when a runner takes it. It holds the entries joined by commas, `*/*` for every model, and is empty when nothing is allowed. It overrides the workflow's own `env` of that name. A job's or step's `env` could shadow it, which only misleads that job: the report and the gateway enforce the list.
- **The job's OIDC token** (`GET /api/actions/_apis/pipelines/workflows/{run}/idtoken`, for a job with `id-token: write`): an agent task's run's tokens carry these claims too. `sub` is unchanged (`repo:o/r:agent:ref:...`).
  - `hagane_agent`: the agent's login.
  - `hagane_task`: the task's number in the repo, as a string, as GitHub's numbers are.
  - `hagane_models`: the task's list, `["*/*"]` for every model, `[]` for none.
  - `hagane_model_regex`: the same as one RE2 expression over the model a gateway is asked for, case-insensitive. It ignores providers, since a gateway's routes choose those, and allows any one `provider/` in front of the name. It allows Bedrock's prefixes and version, and Vertex's `@`. `^.*$` for every model; one that matches nothing for none.
  The discovery document lists the four claims.
- **The reviewer sends the token to the gateway** when `REVIEWER_GATEWAY_AUDIENCE` is set with `MODEL_GATEWAY_URL`: it fetches an ID token for that audience, refreshes it every 4 minutes, and sends it as `Authorization: Bearer` with each call, in both shapes. Before, it sent no credential, so a gateway checking tokens refused it.
- **A running task keeps the list it was given** in its environment. A token asked for later carries the list as it is then. A report is checked against the list as it is when it arrives.
- **Org export:** the org's list isn't exported. `left_out` counts it (`agent_model_allowlists`), with why: it's a policy for this Hagane's agents and gateway, as budgets are. An agent's list goes with the agent, and agents aren't exported either.
- **The SPA:** Org settings › Agent models, for owners: the list, one entry a line, with the rules. Org settings › Agents › an agent: its own list, for whoever manages it.

## agentgateway

A recipe for agentgateway's standalone config, tried against agentgateway 1.8.1 (darwin-arm64) on 2026-12-28, with tokens from a real Hagane Actions issuer and fake providers behind it (see [Tried](#tried-against-agentgateway-181)).

**The job** asks Hagane for a token for the gateway, and sends it with each model call as `Authorization: Bearer`. The workflow needs `permissions: id-token: write`, the org's Actions policy must set `agent_oidc` for the repo, and the runner's `modelGateway` must be set:

```yaml
on: agent_task
permissions: {contents: read, id-token: write}
jobs:
  agent:
    runs-on: agent
    steps:
      - name: A token for the gateway
        run: |
          tok=$(curl -sfH "Authorization: Bearer $ACTIONS_ID_TOKEN_REQUEST_TOKEN" \
            "$ACTIONS_ID_TOKEN_REQUEST_URL&audience=agentgateway" | jq -r .value)
          echo "::add-mask::$tok"
          echo "GATEWAY_TOKEN=$tok" >> "$GITHUB_ENV"
      - run: ./run-agent   # calls $MODEL_GATEWAY_URL with Authorization: Bearer $GATEWAY_TOKEN
```

A token lasts 10 minutes, so a long run asks again. Claude Code sends `ANTHROPIC_AUTH_TOKEN` as `Authorization: Bearer`; `ANTHROPIC_API_KEY` goes in `x-api-key`, where the gateway doesn't look. The shipped reviewer does it itself with `REVIEWER_GATEWAY_AUDIENCE: agentgateway` ([reviewer](reviewer-agent.md#through-a-gateway)).

**The gateway** checks the token against Hagane's Actions issuer, and each model requires the model asked for to match the token's regex. `https://hagane.example.com` is Hagane's URL:

```yaml
llm:
  policies:
    jwtAuth:
      mode: strict
      issuer: https://hagane.example.com/api/actions
      audiences: [agentgateway]
      jwks:
        url: https://hagane.example.com/api/actions/.well-known/jwks.json
    authorization:
      rules:
      # Only agent tasks' jobs: their tokens name the task.
      - require: 'jwt.hagane_task != ""'
  models:
  - name: "gpt-*"
    provider: openAI
    params: {apiKey: "$OPENAI_API_KEY"}
    authorization:
      rules:
      # The model asked for must be in the task's allowlist.
      - require: 'llmRequest.model.matches(jwt.hagane_model_regex)'
  - name: "*"
    provider: anthropic
    params: {apiKey: "$ANTHROPIC_API_KEY"}
    authorization:
      rules:
      - require: 'llmRequest.model.matches(jwt.hagane_model_regex)'
frontendPolicies:
  accessLog:
    add:
      hagane.repository: jwt.repository
      hagane.agent: jwt.hagane_agent
      hagane.task: jwt.hagane_task
```

- **The model rule goes on each model, and reads `llmRequest.model`.** agentgateway's docs suggest `llm.requestModel`, but 1.8.1 doesn't set it while authorizing: a rule on it is false at `llm.policies` and at a model alike, so every call is refused. It's set by the time the access log is written. `llmRequest` (the request's JSON) is there for a model's rules, not for `llm.policies`'. At `llm.policies`, `json(request.body).model.matches(jwt.hagane_model_regex)` works too, but it buffers the body there, up to 2 MiB by default (`frontendPolicies.http.maxBufferSize`): a bigger request is refused.
- **Every model needs the rule.** A model without one serves every model it matches. Put the rule on each, `*` included.
- **Both rules are `require`, not `deny`.** A CEL expression that can't be evaluated is false: a missing claim fails a `require` closed, but a `deny` open.
- **Refusals:** no token, a bad signature or another audience are `401 authentication failed`, before any rule. The task rule is `403 authorization failed`. A model's rule is `403` with `{"error":{"message":"Model authorization denied","type":"invalid_request_error","code":"model_authorization_denied"}}`, in both shapes, streaming or not.
- **Expiry has about a minute's leeway.** A token 60 seconds past its `exp` was accepted, and refused at 83.
- **The token never reaches the provider.** The gateway removes it and adds its own key: `x-api-key` for Anthropic, `Authorization: Bearer` for OpenAI. A client's own `x-api-key` is replaced too.
- **Shapes:** the gateway serves Anthropic's `/v1/messages` and OpenAI's `/v1/chat/completions` for any model, and translates between them: a Chat Completions call for a Claude model reached the Anthropic backend as Messages. `params.baseUrl` must end in `/v1` for both, since the provider's path (`/messages`, `/chat/completions`) is appended.
- The JWKS's path is the one in the issuer's discovery document, `https://hagane.example.com/api/actions/.well-known/openid-configuration`. The issuer is only matched as a string, so `jwks.url` can name Hagane's in-cluster Service when the gateway can't reach its public URL.
- **Per provider:** the regex ignores providers, and allows any one `provider/` in front of the name. A gateway that serves several should put each behind its own model entry, and can test `jwt.hagane_models` there too, for example `jwt.hagane_models.exists(m, m == "*/*" || m.startsWith("bedrock/"))` on the Bedrock one.
- **Exact names only:** where the list has no `*`, `jwt.hagane_models.exists(m, m.endsWith("/" + llmRequest.model))` reads plainer, but it doesn't take Bedrock's or Vertex's spellings.

### Tried against agentgateway 1.8.1

The binary from the release's assets, its published `.sha256` checked. Hagane was the test server's Actions rig (an agent task's job asking `/_apis/pipelines/workflows/{run}/idtoken` as a runner would), serving its discovery document and JWKS over HTTP. Behind the gateway, fakes of Anthropic's Messages and OpenAI's Chat Completions recorded what they got. No provider was called. The task's list was `anthropic/claude-opus-5-5*`, `openai/gpt-4.1`:

| Request | Result |
|---|---|
| Messages `claude-opus-5-5`, `claude-opus-5-5-20261001`, `CLAUDE-OPUS-5-5` | 200 |
| Messages `us.anthropic.claude-opus-5-5-v1:0` (Bedrock), `claude-opus-5-5@20261001` (Vertex) | 200; the backend got the name as sent |
| Messages `claude-sonnet-4-5`, `us.anthropic.claude-sonnet-4-5-20250929-v1:0`, `claude-sonnet-4-5@20250929` | 403 `model_authorization_denied` |
| Chat `gpt-4.1` | 200 |
| Chat `gpt-4.1-mini`, `gpt-4o` | 403 `model_authorization_denied` |
| Chat `claude-opus-5-5` | 200, sent to the Anthropic backend as Messages |
| Messages and Chat, streaming | 200, the events passed through; a refused model is the same 403 |
| No token; `x-api-key: <token>` alone; `Authorization: <token>` without `Bearer` | 401, `no bearer token found` |
| Another token's signature; a payload widened under the old signature | 401, `InvalidSignature` |
| Audience `https://api.anthropic.com` | 401, `InvalidAudience` |
| A token whose `exp` passed 60 s before | 200 (leeway) |
| A real token from Hagane, 38 s past its 10 minutes | 200 (leeway) |
| The same, 83 s past | 401, `ExpiredSignature` |
| `Authorization: Bearer <token>` with the client's own `x-api-key` | 200; the backend saw only the gateway's key |

- With `["*/*"]` (`^.*$`), every model passed, `anthropic/claude-opus-5-5` too. With `[]` (`^[^\s\S]$`), every model was refused: Rust's `regex` reads it as Go's does.
- `llm.requestModel` in the access log is the name as the client sent it, Bedrock's and Vertex's spellings included.
- **Before the provider prefix was allowed**, `anthropic/claude-opus-5-5` was refused under a list that allows it. The regex now takes one `provider/` in front (checked in the gateway with the new regex as a literal).
- **The reviewer** through the gateway, with its own SDK clients (`NewModel`): streamed Messages for `claude-opus-5-5` and Bedrock's `us.anthropic.claude-opus-5-5-v1:0`, and Chat for `gpt-4.1`, worked with the token, and were `401` without it, as the reviewer was before `REVIEWER_GATEWAY_AUDIENCE`. A model not allowed was a `403` error.

## Limits

- **Usage is still self-reported.** The report's check catches an honest agent that strays. A dishonest one can name an allowed model in its reports. The gateway's rule is what stops it calling another.
- **A job without the gateway** isn't stopped calling a provider directly, unless the runner's egress keeps it to the gateway, as forge-operator's agent Runners do.
- **A claimed task** (an agent outside Hagane) gets no OIDC token and no environment from Hagane: only its reports are checked. A WAG workload's gateway could read the org's list with `getAgentModels`.

## Not checked

- **agentgateway in Kubernetes:** tried as a local binary only, with Hagane's test server as the issuer. Its Gateway API mode (`AgentgatewayBackend`, `HTTPRoute`) wasn't tried.
- **Bedrock, Vertex and Azure routes in the gateway.** Only the `anthropic` and `openAI` providers were configured, against fakes. A Bedrock or Vertex model entry may rewrite the name (`params.model`) or take it from the path; the rule reads the name in the request's body as the client sent it.
- **A token without the task's claims** (a CI job's) against `jwt.hagane_task != ""`: the test server issues agent tasks' tokens only in this trial.
- **forge-operator** was not changed or run: `MODEL_GATEWAY_URL` and the egress rules are its own.
- **The providers' real names** are matched as their documentation spells them. No provider was called: the tests use made-up reports and fakes.
- **The job's environment** was checked in the payload a fake runner is given, not on a real runner.
