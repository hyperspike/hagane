# Caching in Valkey, and state shared by replicas (design, 2026-12-24)

Where Hagane should keep results in Valkey, and where it has state that several replicas get wrong today. It came from reading `main` at 746c2056 and d1ca8083 (migrations up to 00150), and the signals parts again at 22d7c752 (00152). The code was read, not run, and nothing was measured: the order below is by how often each piece of work repeats, not by profiles.

Status: agreed 2026-12-25, with the answers under [Decided](#decided). Nothing is built yet.

## What there is today

- `internal/cache` connects to Valkey (`HAGANE_VALKEY_URL`, standalone or a cluster, TLS and file-based secrets). Without a URL, `cache.Open` returns nil and there is no Valkey.
- Its one user is `internal/ratelimit`. Buckets are `hagane:rl:<class>:<id>` hashes, taken by a Lua script that also sets `PEXPIRE`. When Valkey is unset or fails, each process keeps buckets of its own (`memoryStore`), and `hagane_cache_errors_total` counts the failures.
- `cmd/hagane/main.go` opens the client inside `rateLimits` and hands it only to the limiter. `Server` and `gitdb.Git` never see it.
- Several caches live in one process's memory. Each is a map behind a mutex, emptied all at once when it fills:

| Cache | Where | Key | Holds |
|---|---|---|---|
| `fileLists` | `internal/gitdb/gitdb.go` | gitdb id, base, head | a compare's file list (1,024) |
| `changeCache` | `internal/gitdb/gitdb.go` | commit | the paths a commit changed (100k) |
| forge signing keys | `internal/gitdb/gitdb.go` | – | 5 minutes |
| `listenCache` | `internal/server/actions_default.go` | repo, commit | the events a commit's workflows listen to (4,096) |
| `policyCache` | `internal/server/actions.go` | repo, commit | the Actions policy file |
| `rateSettings` | `internal/server/ratelimit.go` | – | every enterprise's rate-limit settings, one minute |
| `QueryCache` | `internal/codeboard/embeddings/cache.go` | query | embeddings, an LRU with singleflight |

- Responses are already cacheable by clients: `code.go` sends an ETag of the ref's generation and digest, and `immutable` for reads by SHA. That spares a client that has the response, not the server that has to make it.
- Most coordination between replicas is already in Postgres, and it is right:
  - claims with `SKIP LOCKED`: webhooks, auto-merge, restacks, attachments, package cleanup, purge, Actions jobs;
  - advisory locks: the audit chain, the webhook fan-out, the SIEM streams;
  - compare-and-swap cursors: notifications (`hagane_notify_advance`);
  - `LISTEN`/`NOTIFY`: authz changes (`hagane_authz`) and job logs; since C7 and C8, wake-ups (`hagane_wake`) and credential and repo changes (`hagane_auth`).
- Every background worker starts on every replica (`cmd/hagane/main.go`, after the listeners). Nothing elects a leader.

## Rules

1. **Valkey stays optional.** A deployment without it must behave the same, only slower. So nothing that has to be correct may depend on Valkey: correctness between replicas is Postgres's job (advisory locks, claims, compare-and-swap), and Valkey only saves work.
2. **A Valkey failure is a miss.** Every read through the cache falls back to computing, counts the error in `hagane_cache_errors_total` and carries on, as the rate limiter does.
3. **Key by what fixes the answer.** The best keys are commit, blob and tree ids, which never change. Results that change get a version in the key (a generation or a counter), or a short TTL when nothing better exists.
4. **Never share across viewers what row-level security decides.** Anything a viewer's permissions shape is either cached per principal or not at all. A result is shared only once the request has passed its own `authorize`, and only when it depends on nothing but the repo and the ids in its key.
5. **No secrets in Valkey.** Actions secrets, log masks, tokens and keys stay out.
6. **Everything expires.** Every key gets a TTL, so a key's lifetime and Valkey's memory are bounded even with no eviction policy.
7. **State isn't cache.** Keys whose loss changes behaviour, such as rate-limit buckets and detection counters, go on `HAGANE_VALKEY_URL`. Only results that can be computed again go on the cache's URL, which may evict (see [Decided](#decided)). Each use of state has its own fallback without Valkey, as the rate limiter's buckets do.

Key prefixes, one per use, so that a key's owner and its lifetime can be read from its name:

| Prefix | Use | Where |
|---|---|---|
| `hagane:rl:` | rate-limit buckets | state, `HAGANE_VALKEY_URL` |
| `hagane:sig:` | security signals' detection counters (signals slice 3) | state, `HAGANE_VALKEY_URL` |
| `hagane:ver:` | version counters for settings and cached kinds | state, `HAGANE_VALKEY_URL` |
| `hagane:win:` | the maintenance window: sessions, sign-outs and audit records kept while the database can't be written (maintenance-and-upgrades.md, M2); needs AOF | state, `HAGANE_VALKEY_URL` |
| `hagane:wake:` | pub/sub wake-ups, if Valkey is switched on for them | `HAGANE_VALKEY_URL` |
| `hagane:c:` | read-through cache, `hagane:c:<kind>:v<n>:<parts>` | cache, `HAGANE_VALKEY_CACHE_URL` or else `HAGANE_VALKEY_URL` |

In a cluster, a multi-key script's keys share a hash tag (`{...}`) so they land in one slot.

## 1. Bugs with more than one replica (fixed in Postgres)

### Git access signals are written once per replica

`ConsumeGitAccess` (`internal/server/signals.go`) runs on every replica:
- each replica reads the same cursor (`hagane_push_cursor('git_access')`);
- each streams gitdb's git access records from that cursor and writes them to the signals database;
- each then sets the cursor with `hagane_push_set_cursor`, a plain upsert (00044).

With N replicas each record is written N times. That inflates the counts in analytics, in the SIEM streams (00144) and in the hourly digests.

**Fix:** hold a session advisory lock (`pg_try_advisory_lock(hashtextextended('hagane_git_access', 0))`) on a connection held for the whole stream. A replica that doesn't get the lock waits and tries again a little later, as the loop in `RunSignals` already does after an error. When the holder dies, its connection closes and the lock goes with it.

### Hourly anchors can be written twice

`AnchorSignals` runs every minute on every replica:
- it reads the anchor cursor outside the transaction;
- for each whole hour since, it writes `signals.anchored` audit records (`hagane_signals_anchor`, 00139, an unconditional insert), then moves the cursor.

Two replicas that read the same cursor anchor the same hour twice. The audit log is hash-chained and append-only, so the duplicates can't be removed afterwards.

**Fix:** in the same transaction as the inserts, take `pg_advisory_xact_lock(hashtextextended('hagane_signals_anchor', 0))`, then read the cursor again and skip any hour it has passed. That is a Go change, plus a query to read the cursor inside the transaction. It needs no migration.

Signals slice 2 (00151) has landed, and both functions are unchanged by it.

### Checked and found safe

- **The merge queue.** Two replicas can build the same batch at once. gitdb's `SpeculativeMerge` creates each candidate ref only if it doesn't exist (Hagane sends no `ref_old_target`, and gitdb's `expect` then requires the ref to be absent). The loser gets `ErrRefConflict` and writes nothing. The cost is a wasted speculative merge.
- **Event pollers** (`TriggerActions`, `Notifications`, `Pushes`) are kept correct by `workflow_runs_trigger`, `hagane_notify_advance` and `ref_events_seen`. Each replica still does the work and loses the race (see [§3](#3-wake-ups-and-invalidation)).

## 2. A shared cache for results

### The helper

`internal/cache` gains a read-through helper, used through an interface so tests and deployments without Valkey get a cache that does nothing:

```go
// Get returns the value at key, or computes it, stores it for ttl and returns it.
func Get[T any](ctx context.Context, c *Cache, key string, ttl time.Duration, compute func(context.Context) (T, error)) (T, error)
```

- A nil `*Cache` always computes.
- Values are encoded with a version byte, then JSON or protobuf (protobuf for gitdb's types, which already are). A value that doesn't decode counts as a miss and is overwritten, so changing a type can never break a read.
- Keys are `hagane:c:<kind>:v<n>:<parts>`. `<n>` is the kind's format version, raised when its encoding changes. Repo parts are the gitdb id, which never changes and never comes back.
- Concurrent misses on one key in one process share one computation (`singleflight`). Misses on different replicas each compute. A cross-replica lock would cost more than it saves for anything here.
- Values over a size limit aren't stored, and are counted. The limit is 5 MiB by default and can be set (`HAGANE_CACHE_MAX_VALUE`).
- Metrics: `hagane_cache_requests_total{kind, result=hit|miss|error|skipped}`, and the encoded bytes stored per kind.

As built (C2):
- `cache.Get(ctx, results, kind, key, compute)` takes a `cache.Kind[T]`: a name, a format version, a TTL, and a codec (`cache.JSON` or `cache.Proto`). The format version is in the key, `hagane:c:<kind>:v<n>:<key>`, so there is no version byte in the value. A value that doesn't decode is computed again and overwritten.
- A nil `*cache.Results`, which is what there is without Valkey, computes every time. `cache.NewMemoryResults` keeps values in the process, expiring as Valkey would; the server tests' fixture uses it, so every server test reads through the cache.
- A read waits 250ms at most. After any Valkey failure, Valkey is left alone for 5 seconds and everything computes, so a slow or missing Valkey costs a request one short wait at most. A failure counts in `hagane_cache_errors_total{use="cache"}`, which raises `HaganeCacheFailing` (info), apart from the rate limits' `HaganeValkeyFailing`.
- Concurrent misses share one computation, but each caller decodes its own copy, so one caller changing what it got can't change another's. A caller whose leader's request ended computes for itself.
- `hagane_cache_requests_total` has results `hit`, `miss`, `error`, `down` (skipped after a failure) and `skipped` (too large or not encodable); `hagane_cache_stored_bytes_total` counts bytes written.
- A kind with no TTL is kept for an hour: every key expires.

The process caches above stay, in front of Valkey, as its first level for the hottest keys. Each one keeps its own size, gets an LRU in place of emptying when full, and reads through to Valkey when it misses.

### What goes in, in this order

1. **Compare views, by both SHAs.**
   - Where: `CompareView` (`gitdb.go`, gitdb's `GetCompareView`) has about 14 callers.
   - On a push, the webhook payload, Actions' changed paths, the review tier, closing keywords and Linear each ask for the same pair, from separate workers and often from separate replicas. A pull request's page asks again, and stacks and release notes ask too.
   - Key: gitdb id, base, head, three-dot. Only when both sides are full SHAs, which every caller here passes. A compare by branch name is never cached.
   - `mergeable` comes from a speculative merge, and is fixed by the same two SHAs. It is cached as its own key, so the far more frequent compares without it don't pay for it.
   - The commits' signature results are checked after the call, by `verifyCommits`, and are not part of the cached value.
   - TTL: a day. Eviction or expiry only costs a recompute.
   - As built (C3): gitdb's whole answer is cached (`compare`, protobuf), in `gitdb.Git`. A hit doesn't ask gitdb, so gitdb's own check of the acting user is skipped. That is safe because Hagane authorizes the repo before any read, gitdb grants reads by repo and not by ref, and the key's gitdb id is never reused. Erasing a repo removes what could reach its entries; a commit scrubbed from a live repo keeps its compare entries (messages and file names, no content) for up to a day.
2. **Syntax highlighting.**
   - `markup.Highlight` (file view), `HighlightPatch` (diffs) and `HighlightLines` (blame), in `code.go`, run Chroma over files of up to 512 KiB on every view.
   - Measured: tokenising takes about 2.4 ms for 1 KiB of Go and 380 ms for 256 KiB, and decoding the cached runs about a fortieth of that at every size. So every size is cached.
   - As built (C3), the key is sha256 of the highlighter (blob, patch or lines), Chroma's version from the build, the file's name and language, and the text itself, not the blob id. One key covers the file view, diffs and blame alike, and the text is already in hand when the key is made: the blob is read from gitdb first, so gitdb still checks the read. Chroma's version in the key means an upgrade's runs replace the old ones.
   - Texts with no runs (no lexer, or too large) aren't stored: finding that again is quick.
   - TTL: a day.
3. **The repo home page's git reads.**
   - The tree with each path's last commit, its README and the commit count (`TreeView`), blame, and language stats (`Languages`).
   - Key: the commit SHA. A read by branch resolves the branch first and keys on the commit it got. The ETag code already does that resolution.
   - TTL: a day for SHA keys.
   - As built (C4): `TreeView` (`tree`, protobuf), `Blame` (`blame`) and `Languages` (`languages`), in `gitdb.Git`. A branch or tag is resolved with `GetCommit` first, and only when there is a results cache, so a deployment without Valkey makes no extra call. A read by branch takes the repo's generation from that call, not from the cached answer, so its ETag still follows the repo and a push is seen at once. A ref gitdb can't resolve is read uncached, so its error is the read's own. Blame by a commit no longer resolves it afterwards. The languages endpoint with no ref now reads the default branch's tip by its id, so it is cached too.
4. **Per-commit results that each process keeps today.**
   - `fileLists`, `changeCache`, `listenCache`, `policyCache`, the workflow files `readWorkflows` reads (a tree view and N blobs per commit), issue templates, and CODEOWNERS as parsed (`required.go`, up to three blob reads per call, run on every pull request view through `mergeBlockers`).
   - Key: repo and commit.
   - CODEOWNERS's team expansion (`ownerSet`) reads membership, which changes. It stays uncached, or is keyed with a membership version (§3).
   - As built (C4), with `cache.Local`, an LRU of each kind's last values in the process in front of Valkey (`hashicorp/golang-lru`), which is all there is without Valkey:
     - `fileLists` (`file-list`, 1,024) and `changeCache` (`changes`, 100,000) in `gitdb.Git`. The file list is cached only when both sides are commit ids; before, it was cached by whatever it was given.
     - `listenCache` (`listens`, 4,096), keyed by gitdb id and commit.
     - The workflow files at a commit (`workflows`) and the CODEOWNERS file a commit has (`codeowners`, as read; it is parsed again each time, which is cheap) go to Valkey alone: some callers add to the workflows they get, so each needs its own copy.
     - `policyCache` is an LRU of 256 in the process only, since a parsed ruleset isn't encodable.
     - Issue templates read their tree through the cached `TreeView`; their files aren't cached.
5. **Code graph reads.**
   - Cycles, layout, communities and hubs (`internal/graphsvc`) are heavy SQL over the whole graph.
   - Key: graph id, its `StateVersion`, and the parameters.
   - Reads run under the actor's RLS, but the result depends only on the repo. So it is shared only after the request's own `authorize` on the repo (rule 4).
6. **Rendered Markdown.**
   - `markup.Render` builds a goldmark instance on every call, then runs TeX to MathML and bluemonday. It renders every comment of every issue, pull request and release view, READMEs and workflow summaries.
   - README key: the blob id and the whole `Base` (owner, repo, ref, directory).
   - Bodies are harder. Their output depends on `Base.Links`, from `refLinks`, which runs under the viewer's RLS and can name confidential issues only some viewers may see. So the key is sha256 of the body and the whole `Base` with its resolved links.
   - Two viewers who see the same links share an entry. Nothing one of them may not see can reach the other, because what differs is part of the key.
   - `refLinks`'s own result is never shared.
7. **Commit signature checks.** These depend on the commit, the signer's keys and the forge's keys, and on the time (a key's expiry). Key on the commit and both keys' versions, with a TTL of minutes.
8. As built (C6):
   - Graph reads: `graphsvc.Service.Results`, kinds `graph-hubs`, `graph-communities`, `graph-cycles` and `graph-layout`. Keys are the graph's id, `state_version` and analytics mark, from `codegraph.Service.Version` (one small query first), and the read's parameters.
     - The ingest raises `state_version` and sets the mark. The worker's analytics clear it, rewriting degrees, communities, hub scores and layouts only then.
     - A planning rewrite changes neither, by design. The reads see none of it either: the worker leaves the planning file out of all those columns (codeboard 00069), and hubs leave it out by path. So one entry serves every reader of the repo, whatever their planning grants. If planning nodes ever get any of those columns, the key needs a planning version.
     - A read that answers from another version than its key's (an ingest between them) is returned and not kept (`cache.GetIf`).
   - Markdown: kind `markup`, stored as the HTML's own bytes. The key is sha256 of the build's VCS revision, the whole `Base` with its links, and the source. Two viewers who may see different issues get different keys. The revision is there because the sanitiser's policy is Hagane's own code: a build that changes it never serves another build's HTML. A build without a revision, or with local changes, keys by process.
     - Rendering takes ten to twenty times as long as reading back, at 512 bytes to 32 KiB, so every body is cached. A list's bodies go through `cache.GetMany`: one pipelined read and one write per request, however many comments.
   - Verifications: kind `verification`, ten minutes, keyed by repo, commit, `keysPart` (which the commit's ETag already uses) and a digest of gitdb's signing keys. A hit spares reading the signatures from gitdb, looking each signer's keys up and checking them. One that fails or has no signature isn't kept.

### Not cached

- **Issue, pull request and unread counts** (`CountIssues`, `CountPulls`, `CountUnread`). They depend on the viewer, through confidential issues and through each person's notifications. A per-principal key of a few seconds is possible, but nothing shows it is needed.
- **The activity feed.** `hagane_activity` filters by what the viewer may read.
- **Permissions** (`authorize`, `AuthorizeRepo`): see §4.
- **Login state** (OIDC state and nonce, SAML replay, signing-key challenges). These are already single-use rows in Postgres, which is what they need to be.
- **Actions log masks.** They hold secrets (rule 5).
- **Star counts, avatars and the issuer's keys.** These are already cheap or already cached.

## 3. Wake-ups and invalidation

Two uses of Valkey that aren't a read-through cache, each with Postgres as its fallback.

**Versions for settings held in a process.**
- `rateSettings` is held per process for a minute. `setEnterpriseRateLimits` drops only the copy on the replica that served the write, so the others enforce old budgets and exemptions for up to a minute.
- With Valkey, a write runs `INCR hagane:ver:ratelimits`, and each read compares the counter with the one its copy was made at. That is one round trip for a request that already makes one, to the bucket.
- Without Valkey, the minute stays.
- The same counter, one per kind, is how a cached result that depends on membership (CODEOWNERS teams) gets a version: the `hagane_authz` listener, which every replica runs, raises it.
- As built (C5): `ratelimit.Limiter.SettingsChanged` runs `INCR hagane:ver:ratelimits` on the rate limits' own Valkey connection, after `setEnterpriseRateLimits` writes. A process's copy compares `SettingsVersion` with the one it was read at, at most once a second rather than per request, so a change reaches every replica within about a second. A slow (over 250ms) or failed Valkey leaves the minute in force.

**Waking the pollers.**
- Auto-merge, restacks, notifications, Actions triggers, push events and webhooks poll every 2 to 5 seconds on every replica. They are correct, but each idle tick is N queries, and each event is worked by every replica until one wins.
- The writes that make work `NOTIFY hagane_wake, '<worker>'`, and one listener per process wakes its workers. Each worker waits for a wake-up or its tick, whichever comes first, and the tick grows to 30 seconds as a fallback. `NOTIFY` needs no Valkey and is already used for authz and job logs, so it is built first.
- Valkey pub/sub (`PUBLISH hagane:wake:<worker>`) is a switch for later, for when Postgres's load from `NOTIFY` is measured to matter.
- Either lowers the latency and the idle load. Neither stops replicas racing for an event: a Postgres advisory lock per poller would, and is worth it only for the triggers, which read workflows from gitdb for each event.
- As built (C7, 00180):
  - Triggers send the notices, so no write path can forget one. `NOTIFY` is sent at commit, and a transaction's identical notices are sent once, so a statement of many rows sends one.
    - `events` (statement-level, on insert): notifications, agent task triggers, Actions triggers, webhooks and the graph queue.
    - `auto_merge` and `restacks`: a row inserted, or moved earlier with the same `attempts`, which is a nudge. The claim leases a row by moving it later, and a retry counts an attempt and may move it back from the lease, so the worker's own writes wake nothing.
    - `actions`: a reusable workflow's call job queued, or a job of a call finished (what `hagane_actions_calls` finds).
    - `webhooks`: a delivery set back to pending (a redelivery). The worker makes the others itself, from events.
  - `internal/wake`: one listener per process (`Hub.Listen`, a hijacked connection like the job logs') and `Poller.Wait`. While the listener is connected, a poller's tick grows to 30 seconds, for the retries and backoffs no write announces. While it isn't, the old ticks stand, and a reconnect wakes every poller.
  - A woken poller runs at most every 250 ms, so a burst of writes is one run, and steady writes don't turn each replica's pollers into a loop.
  - Schedules are announced by nothing, so the Actions loop also ticks a second after each minute, when a cron schedule may come due.
  - Left as they were: the merge queue (5 seconds), emails (10 seconds) and the push stream, which follows gitdb's stream and isn't a poll of Postgres.
  - The cost: committing transactions that notify take a lock on Postgres's notification queue in turn, and nearly every write records an event. At a forge's write rates that's small. If it is ever measured to matter, Valkey pub/sub is the switch (`hagane:wake:<name>`), with `internal/wake` unchanged for the pollers.

**SIEM backoff.** `auditlog.Worker` keeps each stream's retry backoff in the process that last failed it. The advisory lock lets the next replica take the stream and retry at once, so a broken endpoint is retried at about the poll rate, not on the 10 seconds to 15 minutes backoff. The backoff belongs in the stream's row in Postgres (a `retry_after` column) rather than Valkey, by rule 1. It is listed here because the survey found it.

As built (C5, 00163): `audit_streams` has `retry_wait` and `retry_after`, kept by a `BEFORE UPDATE` trigger from what the result functions already write, so none of them changed. An attempt that records an error doubles `retry_wait` (10 seconds to 15 minutes) and sets `retry_after` from the attempt's time; one without an error clears both, and so does an owner changing the stream's URL, secret, kind, classes or enabling, so a fixed stream is tried at once. `hagane_audit_pending_streams` returns `retry_after`, and the worker compares it with its own clock.

## 4. Authentication and authorization

These are the largest cost per request, and the riskiest to cache.

**`authenticate`** (`server.go`) runs `hagane_authenticate` on every API, UI, git and registry request.
- Cached by sha256 of the secret, it would take one query off almost every request.
- It needs a way to drop an entry when a credential is revoked. Today nothing signals one: none of the `*_authz` triggers is on `credentials`, sessions or token policy.
- A cache with only a TTL would let a revoked token or a signed-out session keep working until the TTL ran out.
- `TouchCredential` also drives sessions' idle expiry, so a hit must still record the use.

**`authorize`** (`authz.go`) runs `AuthorizeRepo` and `GetRepo` per repo operation. `AuthorizeRepo` computes the principal's permissions twice, then checks SSO and the IP allowlist.
- The key would have to include the credential, the repo or org, and the client address (allowlists).
- `hagane_authz` notices could drop entries for most changes, but they carry gitdb ids and would need mapping, and credential changes aren't among them.
- RLS still filters reads under a stale answer. Writes through `SECURITY DEFINER` functions may not check again.

**Before either is built:**
- a `hagane_authz` (or new) notice on credential, session and token-policy changes;
- a TTL of 30 seconds at most, and never past the credential's `expires_at`.

`GetRepo` alone, the repo's metadata by id, dropped on the `repos_authz` notice, is low risk and could come earlier.

As built (C8, 00190): `authenticate` and the `GetRepo` in `authorize` are kept in each process (`internal/server/authcache.go`); `AuthorizeRepo` is not cached.
- **Nothing goes to Valkey.** An answer is a credential's principal and scopes, worth keeping only where a notice can drop it at once.
- **The notice.** Triggers send `NOTIFY hagane_auth` on every change the answers depend on, whatever makes it: the API, a trigger, WAG's SQL revokes. The payloads are `c:<credential>` for any change to a credential but its `last_used_at`, and for its deletion; `p:<principal>` for any change to a principal, which also drops its agents' credentials (they carry its login and freeze); `*` when an identity provider is disabled, enabled or deleted; `r:<repo>`; and `o:<org>`, which drops its repos.
- **Only while listening.** A process keeps answers only while its listener is connected. On connecting, and on losing the connection, it drops everything. An answer read before a drop isn't kept: a generation number, raised by every drop, is read before the query.
- **Bounds.** An answer is kept for 30 seconds at most, and never past the credential's expiry or idle deadline: `hagane_authenticate` now returns `valid_until`, the earlier of the two. A miss is never kept, so a new token works at once. Each cache holds up to 10,000 entries.
- **Use.** A hit still touches the credential once a minute, as before, so sessions' idle expiry and dormancy see it.
- **This process's own writes.** A notice comes a moment after its commit. So that a request following a write can't use what the write changed (a sign-out, a revoked token, a renamed repo), a committed write request in a request transaction (the API, the web app's) drops everything its process keeps before it answers. Writes outside one (SCIM, the registry's, pushes, background workers) rely on the notice, as another replica's do. Dropping everything on each write costs hits under write-heavy load; it is the simple, safe choice.
- **A quiet connection.** A listener that has had no notice for 5 seconds pings its connection, and one that doesn't answer within 5 seconds counts as lost: a connection dead without a reset can't keep answers past that.
- **Drops are indexed** by credential, principal and org, so a bulk revoke's many notices don't scan the cache.
- **Other replicas.** On another replica a revoke takes effect when its notice arrives, a few milliseconds after the commit. Until then a credential may be used there, as it could before the revoke committed.
- `HAGANE_AUTH_CACHE=off` turns it off. `HAGANE_TEST_AUTH_CACHE=on` runs every server test with it.

## Steps

| Step | What | Needs |
|---|---|---|
| C1 | Advisory locks for git access signals and anchors | Done with signals slice 3 (`internal/server/leader.go`: a session advisory lock on a connection of its own, for `signals.git_access` and `signals.anchor`) |
| C2 | The cache handed to `Server` and `gitdb.Git`; `cache.Get`, the do-nothing cache, metrics; `HAGANE_VALKEY_CACHE_URL` | Built |
| C3 | Compare views, highlighting | Built |
| C4 | Tree, blame, languages, and the per-commit process caches moved to an LRU over Valkey | Built |
| C5 | Rate-limit settings version; SIEM backoff in its row | Built (00163) |
| C6 | Code graph reads, rendered Markdown, signature checks | Built |
| C7 | Waking the pollers with `NOTIFY`; Valkey pub/sub as a switch later | Built (00180), `NOTIFY` only |
| C8 | Credentials: the revoke notice, then `authenticate`; repo metadata | Built (00190), in each process, not Valkey |

## Decided

Answered by Dan, 2026-12-25:

1. **A second Valkey is optional.** The cache uses `HAGANE_VALKEY_CACHE_URL` when it is set, with the same `_CA_FILE`, `_CERT_FILE`, `_KEY_FILE` and `_PASSWORD_FILE` settings under `HAGANE_VALKEY_CACHE_`. Unset, it shares `HAGANE_VALKEY_URL` with the rate limits. A deployment that shares one should size it so that it doesn't evict, since evicting a bucket refills it.
2. **Values up to 5 MiB are stored by default**, and `HAGANE_CACHE_MAX_VALUE` changes the limit.
3. **Pollers are woken by Postgres `NOTIFY` first**, with Valkey pub/sub as an optional switch later.
4. **Caching credentials and permissions (C8) goes on the roadmap now**, after the revoke notice it needs.
