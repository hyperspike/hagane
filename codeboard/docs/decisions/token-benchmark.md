# Decision: a token and answer-quality benchmark for the code graph

Status: proposed, 2026-11-29. Build-order steps 1 and 2 were built
2026-12-21: ten pilot questions and tier 1. Results are in
`docs/eval/token-benchmark-report.md`. The tier 2 runner and grader
were built 2026-12-21 (`research/scripts/tokenbench/tier2.py`) and
smoke-tested on Haiku; the Opus pilot (step 3) has not run.

## Context

graphify publishes a benchmark (`BENCHMARKS.md` on its `v8` branch, read
2026-11-29). In its code suite a coding agent (Claude Opus 4.8, at most 14
turns) answers six graded questions about ERPNext (about 1M lines). Each
question is run twice: once with only grep, read and list, and once with
one graphify tool added. An LLM judge grades each answer against gold
atomic key facts, scoring coverage as (covered + 0.5 × partial) / total.
The judge must quote the answer word for word for each verdict. Coverage
is 82.0% with graphify and 70.8% with the baseline, at "about 140K tokens
per query". The document does not say how tokens were counted, whether
tool results are included or how many runs were made. The often-quoted
"71.5x fewer tokens on a 52-file corpus" is not in that document
(`graphify-parity.md`).

Codeboard claims the same benefit: agents that use `graph_query`,
`graph_find` and the other graph tools read less and answer better than
agents that grep. The hook guard (`hook-guard-daemon.md`) even refuses
shell reads in order to push agents onto the graph. None of this has been
measured. The only evaluation is the memory retrieval report
(`docs/eval/retrieval-report.md`), which measures search ranking, not agent
cost.

We want a number we can defend: one that compares Codeboard with grep and
read and with graphify on the same questions, states its method, and
admits where it favours us.

## Decision

Build two tiers of benchmark over a shared question set.

### Question set

- **Corpora**, each pinned to a commit:
  1. Codeboard itself (Go, Vue, SQL, YAML). It exercises the links across a
     system, but its author wrote the tools, so it is a biased corpus.
  2. ERPNext, graphify's corpus (Python and JavaScript), for a direct
     comparison. If graphify's questions are published (`crosstool/` in
     its repository), run them unchanged as well as our own.
  3. One neutral mid-size repository that neither tool was tuned on (to
     choose; see Open questions).
- **About 30 questions per corpus**, in fixed categories:
  - locate: where is X defined or configured;
  - callers and impact: what breaks if Y changes, and which tests cover it;
  - cross-system trace: which handler serves a route, which alert covers a
    metric, which config key a flag reads;
  - architecture: what the main parts are and how they depend on each
    other;
  - change planning: which files and tests a described change touches;
  - negative: the thing asked about does not exist. A good answer says
    so.
- **Each question carries gold atomic key facts and gold anchors**
  (`path:start-end`), checked against the pinned commit. The questions are
  written and frozen before any arm runs.
- **The set is split into a development half and a held-out half.** Tool
  changes made because of benchmark results are judged on the held-out
  half only. The retrieval report tuned its thresholds on the very
  queries it reported on, and that mistake is not repeated here.
- At least some questions should come from someone other than the system's
  author. This is recorded per question.

### Tier 1: static context cost (no agent)

For each question, compare the tokens of:

- **Codeboard's answer material**: the output of a scripted tool sequence
  for the question's category (for example `graph_query` at its default
  2,000-token budget, then `graph_source` on the top hit);
- **the baseline material**: the whole files that contain the gold
  anchors, which is what grep and read would at least have to load;
- **context stuffing**: the whole corpus, as an upper bound.

Also check whether Codeboard's material contains each gold anchor (anchor
recall). Without that check a small token count means nothing.

Tokens are counted with the Messages API `count_tokens` endpoint for the
benchmark's model, not the four-bytes-a-token estimate `graph_query` uses
internally. Counts are cached by content hash, so reruns cost nothing.

This tier is cheap and deterministic and can run in CI. It is also the
kind of measurement that produces flattering ratios like "71.5x", so it is
reported but never used as the headline.

### Tier 2: agent runs (the headline)

A fixed agent answers each question in separate arms:

| Arm | Tools |
| --- | --- |
| A, baseline | Read, Grep, Glob, read-only Bash |
| B, Codeboard | A plus the Codeboard MCP tools, graph synced at the pinned commit |
| B′, Codeboard as shipped | B plus `hook-guard --strict` |
| C, graphify | A plus graphify's MCP server, graph built at the pinned commit (AST-only, as in its benchmark) |

- **Agent:** Claude Code run headless (`claude -p`, stream-JSON output) with
  the same model, effort, turn cap and neutral system prompt in every arm.
  Each run gets a clean configuration: only the arm's MCP servers
  (`--strict-mcp-config`), no user or project settings or hooks except
  B′'s, and a checkout with `CLAUDE.md` and `AGENTS.md` removed, so the
  repository's own instructions do not steer the agent toward a tool. The
  exact flags are confirmed during the pilot.
- **Model:** `claude-opus-5-5` at a fixed effort. Sonnet 5.5 is an optional
  second model, to show whether the graph helps a smaller model more.
- **Turn cap:** 20. A run that reaches the cap is graded on whatever it has
  answered.
- **Runs:** three per question per arm, in shuffled order, reporting the
  median and the range.
- **Recorded per run** (from the stream-JSON usage): fresh input, cache
  write, cache read and output tokens, cost, turns, wall time, and each
  tool call with the `count_tokens` size of its result.
- **Grading:** the same key-fact coverage formula as graphify, so the two
  benchmarks' numbers can be compared. The judge (`claude-opus-5-5`, with
  structured output) must quote the answer word for word for each fact. It
  does not see which arm produced the answer: tool names and tool-call
  transcripts are stripped before grading. A human grades a random 20% of
  answers by hand, and the report gives the agreement rate and Cohen's
  kappa.
- **Headline metrics:** key-fact coverage, and input tokens per question
  for each arm. Cost-weighted tokens are reported too, because a cache read
  costs a twentieth of a fresh input token and arms differ in how much they
  re-read. Tokens per covered key fact combine the two numbers.
  Graph build time and cost are reported separately and are not counted
  per question.

### Where it lives

- Questions, gold facts and anchors go in `research/tokenbench/<corpus>/`.
- The tier 1 runner goes in Go, run by `make eval-tokens`. As built it
  is `integration/tokenbench_test.go`, not `integration/eval/`, so that
  it can reuse the test server helpers.
  - It syncs a copy of this repository's `.git` at the pinned commit; a
    go-git clone would run `git-upload-pack`.
  - Without API credentials it estimates tokens at four bytes a token and
    says so. With `CODEBOARD_TOKENBENCH_COUNT=api` it calls `count_tokens`
    and caches the counts in `research/tokenbench/token-cache.json`.
  - The test server has no embeddings, so its `graph_query` ranks by
    names alone. The report also gives a run against a deployment with
    embeddings.
- The tier 2 runner and grader go in `research/scripts/tokenbench/`.
- Raw results go in `docs/eval/token-benchmark-*.json` and the write-up in
  `docs/eval/token-benchmark-report.md`. The write-up has the same "what it
  is worth" section as the retrieval report. `graphify-parity.md` links to
  it.

## Build order

1. Write ten pilot questions on the Codeboard corpus, with gold facts and
   anchors.
2. Build tier 1 over those questions.
3. Pilot tier 2 with arms A and B, one run each. Confirm the CLI flags,
   check that the arms are isolated (no tool or instruction leaking
   between them), and measure the real cost per run.
4. Decide the full budget from the pilot's cost, then finish the question
   sets and add arms B′ and C and the ERPNext corpus.
5. Do the full run, the hand-grading sample and the report.

## Cost

This is a rough figure until the pilot replaces it. Assume about 150K
input tokens per run, mostly cache reads, about 3K output tokens, and
Claude Opus 5.5 pricing. A run then costs about $0.20. Three corpora × 30
questions × 4 arms × 3 runs is about 1,080 runs, or about $200 to $250
with grading. The pilot costs a few dollars.

## Consequences

- We get a defensible answer to "does the graph save tokens", including
  the possibility that it does not. If an arm reads more through the graph
  than it saves, the report says so.
- A held-out set and per-question provenance cost effort up front. They
  are what makes the number worth more than graphify's six questions.
- The benchmark can steer tool design (budgets, defaults, the hook guard).
  Changes made that way are judged on the held-out half.

## Open questions

- **Neutral corpus.** One Go and one TypeScript repository of 100K to 300K
  lines, for example Prometheus and a mid-size TypeScript service.
- **graphify's questions.** It needs checking whether its ERPNext question
  set and gold facts are in its repository. Its memory datasets are not
  redistributed.
- **Harness.** Driving `claude -p` adds no dependencies. The Claude Agent
  SDK (Python) gives finer control of tools and per-turn usage. Start with
  the CLI and switch only if isolation or accounting needs the SDK.
- **Budget** for the full run, decided after the pilot.
