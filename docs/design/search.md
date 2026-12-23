# Search

*Design, 2026-12-22. Built so far: P1 (Postgres search for issues, pull requests, repos and orgs), P2 (the SPA) and P3 (code search across repos, by text from a trigram index and by meaning), P4 (issues by meaning) and P5 (the distributed issue index, off unless configured).*

Hagane searches issues, pull requests, repos, orgs and code across everything the caller can read, as Forgejo and Gitea do. There is no Elasticsearch, and no other search cluster to run. Postgres answers first. A distributed index built into the `hagane` binary comes later, for when Postgres can't keep up.

## 1. Decisions

- **Postgres first.** Its full-text search (`tsvector`, GIN) and `pg_trgm` are built in. RLS already decides what a caller may read, so search needs no permission model of its own and leaks nothing when it goes stale.
- **Later, Bleve shards over gRPC, shaped like gitdb.** One binary scales from one node to many. Postgres records which node holds which shard (a compare-and-swap, as gitdb's placement is, with no Raft). Nodes index from a change log in Postgres, and a query fans out to the shards the caller can read and merges the results. Shards are rebuilt from Postgres, so nothing is replicated by consensus or backed up.
- **Code search extends Codeboard's work, not Zoekt.** The graph already has per-repo grep and semantic search (`searchGraphCode`, `searchGraphSemantic`, behind `server.GraphSearch`; see [S5](s5-graph.md) §3.1). Forge-wide code search builds on them, with trigram indexing for regex.
- **Ruled out.** Elasticsearch, OpenSearch, Meilisearch and Typesense: each is a separate cluster to run. Zoekt: code search comes from the graph. Antfly: its core is now Zig (Go links it as a C library) and it is pre-1.0. ZincSearch: no release since January 2024.

## 2. The shape

`internal/search` parses queries and declares `search.Backend`:

```go
type Backend interface {
	Issues(ctx context.Context, q Issues, p Page) (Hits, error)
	Repos(ctx context.Context, q Repos, p Page) (Hits, error)
	Orgs(ctx context.Context, q Orgs, p Page) (Hits, error)
}
```

A backend returns only ids, scores and the total. The Postgres backend's issue search is one function, `hagane_search_issues` (§5, question 1, says why). The server then reads each page's rows from Postgres under RLS (`IssueHitsByID`, `ReposByID`, `OrgsByID`) and drops any it can't read. So whatever backend answers, a result shows nothing the caller couldn't read with getIssue or getRepository. A distributed backend must still restrict its search to what the caller may read (Postgres says which repos and orgs). Otherwise pages come back short and totals count what can't be seen.

The Postgres backend (`pgSearch`, internal/server/search.go) runs in the request's transaction:

| Search | Matches | Index (migration 00080, and 00036) |
|---|---|---|
| Issues and pull requests | words in the title and body (title weighted higher), or in a comment | `issues_search`, `issue_comments_search` |
| Repos | words in the name (also split at `-` `_` `.`), topics or description; or a fragment of the name | `repos_search`, `repos_name_trgm`, `repos_topics` |
| Orgs | a fragment of the login or name | `orgs_login_trgm`, `orgs_name_trgm` |

The text configuration is `simple`: no stemming and no stop words, because issue and code vocabulary isn't English prose. The words are parsed with `websearch_to_tsquery`: quoted phrases, `-excluded`, `or`.

## 3. The API

`searchIssues`, `searchRepositories` and `searchOrgs` (`GET /search/{issues,repositories,orgs}?q=`) need the `search.read` permission, which resource `anyone` grants, so anonymous callers may search too. Results come from RLS, which already applies a credential's narrowing: a `repo:read` token finds repos but no issues. Agents are allowed. Each operation's description lists its qualifiers. A qualifier the search doesn't take, or two that contradict each other, is a 400 `invalid_query` saying what to change, rather than silently matching nothing. Paging uses an offset cursor and stops at the first 1000 matches (`search.MaxResults`). Each page carries `total_count`.

### 3.1 Code search

`searchCode` (`GET /search/code`) finds lines of code. `searchCodeSemantic` (`GET /search/code/semantic`) finds declarations by what they do, in plain words. Both take `repo:`, `org:` and `branch:`. `searchCode` also takes `path:`, `case:sensitive` and `/regex/`, and `searchCodeSemantic` takes `kind:`. Postgres lists the repos whose code the caller may read (`repo.contents.read`), in owner/name order (`hagane_code_search_repos`, migration 00085: the permission set once, not RLS's check per row).

**By text**, one query reads them all. A graph build indexes the text of the tree it extracted (`codegraph.IndexText`, Codeboard migration 00062), after ingesting the graph, so the text is the graph's commit:

- `code_text_files` maps each branch's paths to contents, and `code_text_blobs` holds each content once, however many branches and repos share it. A GIN trigram index on the contents finds the files a literal or a regular expression could match without reading the rest.
- `cb_code_text_search` takes the branches to search in order and returns the matching files of those the caller can read (`cb_read_repos()`, as every graph read). Hagane then matches each line with Go's regular expressions and places it in the graph's declarations, as per-repo grep does. A regular expression runs newline-sensitive (`(?n)`), so `^` and `$` work within a line.
- Writes go through `cb_code_text_begin` and `cb_code_text_add`, which need write access to the repo, as a graph build has. The app role has no grant on the tables themselves. Dropping a branch's graph drops its text, and contents no branch holds go with it.

A graph built before this has no text. Its repo is grepped as before, from git (`GraphSearch.Grep`), at most 50 of those a search, and its next build, even one that skips extracting, indexes its text. On 2,000 repos of 50 files each (`TestCodeTextScale`, `HAGANE_SEARCH_SCALE=1`), a search for a rare word or a function takes 8–48 ms. A word in nearly every file takes about 900 ms: every match is sorted before the first 500 are taken. A 5-second statement timeout bounds a search.

**By meaning**, each repo's graph search runs, eight at a time, outside the request's transaction, and the results are merged most similar first. One search covers at most 50 repos. Each repo's semantic search asks for the query's embedding, and `embeddings.QueryCache` in front of the provider answers all but the first, so a search embeds its query once.

A repo whose branch has no graph is counted in `repositories.without_graph`, not treated as an error. `repositories.not_searched` counts the repos skipped over a limit.

### 3.2 The distributed issue index

`internal/searchidx` answers issue and pull request searches in place of Postgres on a process that sets `HAGANE_SEARCH_DIR`. Every such process is a node: it holds some shards, and searches all of them for its own requests. Repo and org searches stay in Postgres. They're small, and most of their cost is working out what the caller can see, which Postgres does either way.

- **Shards.** A repo's issues are in one shard, by a hash of its id (`hagane_search_shard`, `searchidx.ShardOf`), so a search asks only the shards of the repos it may look in. The number of shards (16) and of replicas (2) is fixed when the first node starts.
- **Placement** is in Postgres (migration 00088). A node says it's alive every second. It claims a free replica, or one whose node has been silent for 10 s, by compare-and-swap on the replica's epoch. A search names the epoch it expects, and a node that hasn't reached Postgres for 10 s stops answering, so a node that lost a shard can't serve it. Nodes give up replicas, one at a time, to one that has at least two fewer, and only while another replica can answer.
- **Indexing.** Triggers log each changed issue in `search_changes`, whichever table the write was to (the issue, its comments, labels, assignees or pull request, or a label's name). The event outbox wouldn't do: it's numbered per enterprise, and each handler writes its own events, so a write that isn't a handler's (a purge, or the assignees that go with a deleted principal) has none. Each replica reads the log for itself every half second, in order of transaction id, and only transactions older than any still running, so one that commits late is never skipped. A transaction left open anywhere in the Postgres cluster therefore holds the index back. A new replica scans the shard's issues first. The files record how far they got, so a restarted node goes on from there. Changes are kept for a day, and a replica further behind is rebuilt.
- **Searching.** Postgres works out the repos the caller may read (`hagane_search_scope`), and each shard matches only in those. The nodes return ids and what orders them, never text, and the page is read under RLS as always. A node that fails is retried on the shard's other replica. If some shard has no replica that answers, Postgres answers the whole search instead, so results are never partial.
- **Between nodes** it's gRPC in mutual TLS (`HAGANE_SEARCH_TLS_*`), required beyond loopback. Any certificate the CA signed may search every repo's issue ids, so the CA must sign nothing else.

It differs from Postgres's search in two ways. The words are matched against the title, body and comments together, where Postgres needs them all in the title and body or all in one comment. And matches are ranked by BM25, worked out per shard, where a word in a comment counts a little.

To turn it off for good, unset `HAGANE_SEARCH_DIR` everywhere and run, as the schema owner, `DELETE FROM search_index; TRUNCATE search_replicas, search_changes;`. Until then the log goes on growing with no node to trim it. The same, before starting the nodes again, changes the number of shards.

**When it's worth it.** On 2,000 repos with 200,000 issues (`TestSearchScale`, with `HAGANE_SEARCH_NODES=3`; Postgres and all three nodes on one laptop, which was busy with other work), both give the same number of matches for every search:

| Search | Postgres | Three nodes |
|---|---|---|
| a common word | 106–137 ms | 136–246 ms |
| a rare word | 26–54 ms | 70–204 ms |
| a phrase and an exclusion | 267–369 ms | 117–131 ms |
| `is:open` alone | 160–220 ms | 97–157 ms |
| `label:bug` | 123–285 ms | 41–78 ms |

So at this size Postgres is as good for plain words, and the index isn't worth running for speed. What it buys is taking search's work off the database, and spreading it over more nodes. The log also costs writes: seeding took 177 s with the index on and indexing at the same time, against 49 s without.

## 4. Milestones

| # | What | Done when |
|---|---|---|
| P1 | **Postgres search.** Issues, pull requests, repos and orgs, with qualifiers. | Built: `TestSearch` checks each caller sees only what they can read. |
| P2 | **The SPA.** A search box, a results page per kind, and in-repo search going through `repo:`. | Built: the header's box (`/` focuses it) opens `/search`, with a tab per kind, the filters each takes, and code by text or meaning, each line linked to the file at that line. In-repo search still uses each list's own filter, not `repo:`. |
| P3 | **Forge-wide code search.** `searchCode` reads every readable repo's indexed text in one query, with trigrams; `searchCodeSemantic` fans out to each graph's semantic search (§3.1). | Built: `TestSearchCode` finds the same lines from indexed text and from per-repo grep, each caller only in what they can read; `TestCodeText` checks the index's access and clean-up. |
| P4 | **Semantic search for issues and pull requests.** Embeddings in pgvector, as for code, fused with the text ranking. **Built:** `internal/issuesem` embeds titles and bodies into the graph database (`issue_embeddings`, Codeboard 00063) from a worker feed of changed issues, re-embedding only changed text; best-match issue search fuses the first 100 text matches with 50 semantic ones (reciprocal rank fusion), the semantic ones first passing the search's own filters and permissions; `listSimilarIssues` lists likely duplicates, which the issue page's sidebar shows as "Possible duplicates". They have a similarity floor of their own (`IssueSimilarThreshold`, 0.77 for nomic-embed-text), because two issues score higher than a query and an issue do; it comes from 14 made-up issues, so check it against real ones. | A paraphrase finds the issue (TestSearchIssuesByMeaning). |
| P5 | **The distributed issue index.** Bleve shards on Hagane's nodes, placement in Postgres, fan-out over gRPC, behind `search.Backend` (§3.2). | Built: `TestSearchIndex` runs `TestSearch` on three nodes and crashes one, with no search left to Postgres. |

## 5. Open questions

1. **Cost at scale.** `TestSearchScale` (run with `HAGANE_SEARCH_SCALE=1`; `HAGANE_SEARCH_REPOS` sets the size) measured this on 2026-12-22. Row-level security can't serve text search. `@@` isn't `LEAKPROOF`, so under RLS no text index is used, and the permission function (about 150µs) runs on every row. That took 10 s for 20,000 issues. `hagane_search_issues` therefore works out the readable repos once, then searches only those, by the indexes:

   | Forge | Issue search | Repo search |
   |---|---|---|
   | 200 repos, 20k issues, 40k comments | 30–95 ms | 25–70 ms |
   | 2,000 repos, 200k issues, 400k comments, at first | 265–665 ms | 225–605 ms |
   | 2,000 repos, with `hagane_effective_repos_perms` (00079) | 22–298 ms | 84–221 ms |
   | 2,000 repos, with `hagane_search_repos` (00083) | 22–298 ms | 17–37 ms |

   The set-based permission function (00079) works out the readable repos for a request in one pass, so neither search calls it once per repo any more. Repo search went through RLS until `hagane_search_repos`, which does what `hagane_search_issues` does: the readable repos once, then matching only those. The cost now is `total_count` for issues, which counts every match (`is:open` matches 96k), and phrases (`"the importer" -leak`, about 300 ms), which `ts_rank` reads each matching issue's text for.
2. **Users.** GitHub also searches users. Hagane's principals are scoped to an enterprise. Decide whether `searchUsers` belongs with these operations.
3. **`in:` and negated qualifiers** (`in:title`, `-label:bug`). Both are refused for now. Add them when someone asks.
