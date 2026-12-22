# Token benchmark: pilot report

Pilot of `docs/decisions/token-benchmark.md`, 2026-12-21: build-order steps
1 and 2 (ten questions and tier 1). No agent has run (tier 2), so there is
no answer-quality number yet. Corpus: this repository at `a5a18c0`.

## What was measured

- **Questions:** `research/tokenbench/codeboard/questions.json`. There
  are ten, two per category, five dev and five held-out, with 39 gold
  facts and 26 anchors. They were frozen before the first run. The same
  agent that built much of the code wrote them, so the set favours
  Codeboard.
- **Codeboard material:** a fixed sequence, the same for every question:
  `graph_query` with the question as written, at its default 2,000-token
  budget, then `graph_source` on the first node it lists that is not a
  package or module. Nothing is tuned per question.
- **Baseline material:** the whole files that hold the gold anchors,
  which grep and read would at least have to load.
- **Anchor recall:** whether the Codeboard material points inside each
  anchor's lines. Without it, a small token count means nothing.
- **Tokens are estimates** at four bytes a token. No API credentials were
  available. `make eval-tokens` with `CODEBOARD_TOKENBENCH_COUNT=api`
  counts with `count_tokens` and caches the counts.

## Results

| Run | Codeboard tokens (10 questions) | Anchor-file tokens | Anchors reached |
| --- | --- | --- | --- |
| Test server, no embeddings (`make eval-tokens`) | ~30,300 | ~69,100 | 1 of 26 |
| Live server, embeddings on | ~27,000 (from ~108,200 characters) | ~69,100 | 8 of 26 |

The whole repository's text is about 3.0 million tokens.

Raw results: `token-benchmark-tier1-codeboard.json`.

The live run used the deployment's graph of the same commit (extractor
`codeboard/111`). An agent made the twenty MCP calls by hand, with the
fixed sequence, and counted characters approximately (±15%). Treat its
token figure as indicative. Its anchor counts are exact.

The first live run took the very first node, and `graph_source` refused
a package in 5 of 10 questions. It also reached 8 of 26 anchors. So the
fix added source text but no anchors.

Per question on the live server, anchors reached:

| cb-01 | cb-02 | cb-03 | cb-04 | cb-05 | cb-06 | cb-07 | cb-08 | cb-09 | cb-10 |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 2/2 | 0/1 | 1/7 | 0/1 | 1/4 | 2/2 | 2/2 | 0/4 | 0/2 | 0/1 |

## What it is worth

- **One `graph_query` is cheaper than the anchor files, but mostly by
  missing them.** It uses about 40% of the tokens and reaches 8 of 26
  anchors with embeddings, and 1 of 26 without. The design warned
  exactly against reading the token ratio without the recall.
- **Without embeddings, `graph_query` matches the question's ordinary
  words.** "line", "node", "client" and "rule" pull in OpenAPI schema
  properties and `.codeboard/rules` ahead of the code. A deployment
  without an embedding provider gets this ranking.
- **With embeddings, a one-shot query finds a single declaration.** It
  misses questions whose answer is spread out: the seven callers in
  cb-03, the four places to change in cb-08, and the absence asked about
  in the negative questions. An agent would follow up with
  `graph_neighbors` or `graph_impact`, so tier 1 measures a floor, not
  what an agent gets.
- **Not shown:** whether agents answer better or more cheaply. That is
  tier 2's job.

## Method changes, and why

- **The `graph_source` step now skips packages and modules.** It
  refused them in half of the first live run's questions. This is a
  harness fix, made after that run; both runs are reported above.
- **The runner lives in `integration/tokenbench_test.go`, not
  `integration/eval/`,** to reuse the test server helpers.
- **The pinned commit comes from a copy of `.git`.** go-git's local
  clone would run `git-upload-pack`, which this repository's code never
  does.

## Tried and dropped: rarity-weighted name matching

Tried 2026-12-21, on the test server without embeddings, and not kept. The
change to `graph_query`:

- weigh each query word by how rare its matches are in the graph,
  ln(nodes / matches);
- also search adjacent words joined, so "rust crate" finds `RustCrates`;
- when there are more than eight words, keep the eight rarest.

It was tuned on the dev half and then measured once on held-out:

| Half | Before | After |
| --- | --- | --- |
| Dev | 0 of 17 anchors | 8 of 17 |
| Held-out | 1 of 9 | 0 of 9 |

On held-out, the rarest words were incidental ones, and their matches came
first: `entries.single`, `GuardOptions.Unchanged`, `todos::mustJSON`. Rare
is not relevant. On dev, most of the gain came from joined pairs that
happened to name the functions asked about.

The held-out half has now been seen for this idea. The next ranking change
needs new held-out questions, written before the change and ideally by
someone who did not write the code.

Running one half: `CODEBOARD_TOKENBENCH_SPLIT=dev`. Keeping the raw tool
results: `CODEBOARD_TOKENBENCH_DUMP=<dir>`.

## Next

1. Tier 2 pilot: arms A and B, one run each (build-order step 3). The
   runner is `research/scripts/tokenbench/tier2.py`:
   - `prepare --sync` clones the pinned commit with no later history,
     removes the agent instruction files in a commit of its own, and
     syncs that branch (`tokenbench-a5a18c0`) for arm B;
   - `run` drives `claude -p` with no user, project or local settings,
     only the arm's MCP server, read-only Bash, and the memory, todo and
     signal tools hidden;
   - `grade` has a judge grade each answer with tool names taken out,
     and counts a fact as missing when its quote is not in the answer;
   - `summarize` flags runs whose tool calls reach outside the checkout
     or name another ref, repository or scope.

   A Haiku smoke test on cb-01 found both arms isolated, and arm B
   answered with Grep and Read alone. It costs real model usage.
2. Tier 1 with an embedding provider in the runner, so `make
   eval-tokens` measures what deployments with embeddings get.
3. Lexical ranking in `graph_query`: question words such as "line",
   "rule" and "node" should not outrank code. Rarity weighting did not
   help (above). The next attempt needs a fresh held-out set first.
