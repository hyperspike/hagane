# Search

*Design, 2026-12-22. Built so far: P1 (Postgres search for issues, pull requests, repos and orgs).*

Hagane searches issues, pull requests, repos, orgs and code across everything the caller can read, as Forgejo and Gitea do. There is no Elasticsearch, and no other search cluster to run. Postgres answers first. A distributed index built into the `hagane` binary comes later, for when Postgres can't keep up.

## 1. Decisions

- **Postgres first.** Its full-text search (`tsvector`, GIN) and `pg_trgm` are built in. RLS already decides what a caller may read, so search needs no permission model of its own and leaks nothing when it goes stale.
- **Later, Bleve shards over gRPC, shaped like gitdb.** One binary scales from one node to many. Postgres records which node holds which shard (a compare-and-swap, as gitdb's placement is, with no Raft). Nodes index from the event outbox, and a query fans out to the shards the caller can read and merges the results. Shards are rebuilt from Postgres and git, so nothing is replicated by consensus or backed up.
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

A backend returns only ids, scores and the total. The server then reads each page's rows from Postgres under RLS (`IssueHitsByID`, `ReposByID`, `OrgsByID`) and drops any it can't read. So whatever backend answers, a result shows nothing the caller couldn't read with getIssue or getRepository. A distributed backend must still restrict its search to what the caller may read (Postgres says which repos and orgs). Otherwise pages come back short and totals count what can't be seen.

The Postgres backend (`pgSearch`, internal/server/search.go) runs in the request's transaction:

| Search | Matches | Index (migration 00074, and 00036) |
|---|---|---|
| Issues and pull requests | words in the title and body (title weighted higher), or in a comment | `issues_search`, `issue_comments_search` |
| Repos | words in the name (also split at `-` `_` `.`), topics or description; or a fragment of the name | `repos_search`, `repos_name_trgm`, `repos_topics` |
| Orgs | a fragment of the login or name | `orgs_login_trgm`, `orgs_name_trgm` |

The text configuration is `simple`: no stemming and no stop words, because issue and code vocabulary isn't English prose. The words are parsed with `websearch_to_tsquery`: quoted phrases, `-excluded`, `or`.

## 3. The API

`searchIssues`, `searchRepositories` and `searchOrgs` (`GET /search/{issues,repositories,orgs}?q=`) need the `search.read` permission, which resource `anyone` grants, so anonymous callers may search too. Results come from RLS, which already applies a credential's narrowing: a `repo:read` token finds repos but no issues. Agents are allowed. Each operation's description lists its qualifiers. A qualifier the search doesn't take, or two that contradict each other, is a 400 `invalid_query` saying what to change, rather than silently matching nothing. Paging uses an offset cursor and stops at the first 1000 matches (`search.MaxResults`). Each page carries `total_count`.

## 4. Milestones

| # | What | Done when |
|---|---|---|
| P1 | **Postgres search.** Issues, pull requests, repos and orgs, with qualifiers. | Built: `TestSearch` checks each caller sees only what they can read. |
| P2 | **The SPA.** A search box, a results page per kind, and in-repo search going through `repo:`. | Searching from the header finds issues across repos. |
| P3 | **Forge-wide code search.** Fan out to the graph's grep and semantic search over the caller's repos, then trigram indexing for regex across repos. | `searchCode` finds a symbol across an org's repos. |
| P4 | **Semantic search for issues and pull requests.** Embeddings in pgvector, as for code, fused with the text ranking. | A paraphrase finds the issue. |
| P5 | **The distributed index.** Bleve shards indexed from the outbox, placement in Postgres, fan-out over gRPC, behind `search.Backend`. | The same tests pass with the Bleve backend on three nodes, one of them killed. |

## 5. Open questions

1. **Cost at scale.** RLS evaluates `hagane_request_repo_perms` for each matching row, and `total_count` counts every match. Both grow with the number of matches across the forge. Measure on a large fixture before P5 decides when Postgres stops being enough.
2. **Users.** GitHub also searches users. Hagane's principals are scoped to an enterprise. Decide whether `searchUsers` belongs with these operations.
3. **`in:` and negated qualifiers** (`in:title`, `-label:bug`). Both are refused for now. Add them when someone asks.
