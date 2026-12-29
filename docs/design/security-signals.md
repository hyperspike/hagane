# Security signals, findings and freezes (design, 2026-12-24)

This design maps what each person, bot and agent does, flags what departs from that, records it for investigation, and refuses or freezes when it's dangerous. It also builds clone auditing (roadmap #13), which is its first slice.

Research and Dan's answers: [behaviour analytics](../research/behaviour-analytics.md), whose §10 this design follows.

Status: agreed 2026-12-24, with the answers under [Decided](#decided).

## What there is today

The research (§1, §2) has the detail. In short:
- The audit log records successful writes, chained and streamed. It doesn't record refusals, reads or anonymous callers.
- Credentials keep a `last_used_at`, and sessions keep the address they signed in from. Nothing records where a token or key is used.
- Refusals happen in four places, and none of them records anything:
  - `authorize` and `agentPolicy` on the API;
  - `bearerAuth` (401) and the rate limiter (429, on main since dc36d4f5);
  - `hagane_sso_satisfied` (SSO and IP allowlists, everywhere);
  - gitdb's router asking `AuthzProviderService.Check`, and the policy hook and secret scanning on push.
- gitdb caches `Check` answers, so Hagane can't count fetches from them. gitdb is the only place that sees a clone.
- Valkey (`internal/cache`) arrived with token-policy. Its client, its fallback to process memory, and its metrics are what the in-line counters below use.

## 1. Decisions

From the research's §10, plus what this design adds:
- **Signals have a database of their own:** `hagane_signals`, on the same Postgres instance by default (§2.4).
- **Findings, rules and freezes stay in Hagane's database.** They are few, they need row-level security, audit and joins to principals, and an owner acts on them.
- **Every rule has a mode:** `off`, `notify` or `enforce`. Built-in rules whose response is a freeze ship as `enforce`.
- **`frozen` is a new reversible state** of a principal or a credential, at enterprise or org scope (§5.2). It is separate from SCIM deactivation.
- **ASN by default; city and country opt-in** per enterprise (§3.2).
- **You see your own signals,** on a security page in your settings (§7.1). **Org owners see their org's people and agents,** limited to what they did in the org (§7.2). Findings are seen by membership.
- **Rules are built-in and custom.** Custom rules are managed through the API, and so through MCP (§4.4).
- **An agent run that crosses a trust boundary is refused in-line by default** (§6).

## 2. Signals

A signal is one observed thing: a fetch, a refusal, a sign-in, a credential's use. Signals are not audit records:
- they are far more numerous;
- they are written outside the request's transaction;
- they aren't chained one by one (§2.5).

An audit record says what changed. A signal says what was attempted or read.

### 2.1 What is recorded

| Class | Source | Fields beyond the common ones |
|---|---|---|
| `git.access` | gitdb router (§2.2) | repo, transport (https, ssh), service (upload-pack, receive-pack, archive, bundle), kind (clone, fetch, ls-refs, push), wants, haves, bytes out, outcome |
| `lfs.download` | Hagane LFS handler | repo, objects, bytes |
| `registry.pull` | Hagane registry | repository, digest, bytes (replaces the `package.pulled` log line) |
| `archive.download` | Hagane archive and release-asset handlers | repo, ref, format |
| `api.refused` | `authorize`, `agentPolicy`, `bearerAuth`, the rate limiter, the validator's 404s for unknown repos | operation, status, problem code (`forbidden`, `insufficient_scope`, `sso_required`, `ip_not_allowed`, `token_policy`, `agent_denied`, `not_found`, `rate_limited`, `unauthenticated`; later `trust_boundary`, `frozen`) |
| `git.refused` | gitdb router (a denied `Check`), policy hook, secret scanning | repo, op, ref, reason |
| `auth.signin` | `internal/login` | provider, outcome, failure reason, amr, acr. The audit log keeps its own records, and these sit alongside them |
| `credential.use` | `authenticate` | credential kind, network (§3.1), ASN, user-agent family. Written only when a sighting is new or an hour has passed since it was last written (§3.1) |
| `api.read` | the audit middleware, for operations marked `x-signal: read` | operation, repo. Only reads that matter for exfiltration: contents, archives, issue and pull lists, member and repo lists. Not every GET |
| `agent.step` | `agentPolicy` | run, operation, repo, the run's taint after the step (§6) |
| `workflow.changed` | the ref stream (`pushes.go`), once a push commits | ref, path, blob (the file's new blob id), status, via. One for each workflow file a branch update adds or changes |
| `tag.moved` | the ref stream, once a push commits | ref, before, after, reachable (whether the default branch has the new commit), via |

The common columns follow the research's export columns, so the Iceberg export (siem-export.md) takes these rows as they are:
- `id`, `at`, `enterprise_id`, `org_id`, `class`;
- `principal_id`, `principal_kind`, `on_behalf_of`, `credential_id`, `run`;
- `source_ip`, `asn`, `country` and `city` (only with geo on), `user_agent`, `request_id`;
- `outcome` (allowed, refused), `detail` (jsonb).

**Anonymous callers** are recorded by address, with no principal. They are the only signals about scrapers and credential stuffing.

### 2.2 Clone auditing, in gitdb

gitdb is the only component that sees a fetch, so it records them.

- **A table `git_access`** in gitdb's database (migration 0044):
  - id, at, org, repo;
  - principal, credential, auth method, acting-for;
  - client address, user agent (`GIT_PROTOCOL` and the HTTP `User-Agent` or SSH client version);
  - transport, service, kind, wants, haves, bytes sent, outcome, reason (for refusals).
  - Partitioned by day. Kept for `git_access_retention` (default 7 days), since Hagane keeps its own copy.
- **Kind** comes from the request gitdb already parses for `UnreachableWant`:
  - an upload-pack with wants and no haves is a `clone`;
  - with haves it is a `fetch`;
  - an advertisement alone is `ls-refs`.
  - Shallow and partial clones carry a flag in `detail`.
- **Written when the transfer ends,** in a batch with others (gitdb's writer flushes each second). A transfer cut short records the bytes actually sent.
- **A denied `Check`** is recorded too, as `outcome = refused`. So are answers served from the cache: the router knows it refused even when the forge wasn't asked.
- **`EventService.StreamGitAccess`** streams the table, with the same cursor, scope and at-least-once rules as `StreamRefUpdates`. Only the org's admins and site admins may stream it, since it names who read what.
- **Standalone gitdb** gets clone auditing too: its admin API lists `git_access` (`ListGitAccess`), filtered by repo, principal and time.

Hagane consumes the stream as it consumes the ref stream (`pushes.go`):
- a worker resumes from a stored cursor;
- it maps gitdb principals to Hagane's;
- it adds ASN and geo (§3.2);
- it writes `git.access` and `git.refused` signals.

*As built (SSH keys, 2026-12-29, gitdb on branch ssh-sightings):* gitdb now records a push that committed too, as kind `push`, outcome `ok`, naming its first ref and the credential that pushed. What the push changed is still in the ref stream; the record is there so a credential that only pushes is seen where it is used from (§3.1). Hagane writes no `git.access` for these, since the audit log has the push already.

The stream also answers roadmap #13 by itself. Clone and fetch records go to the audit streams as their own class (below) and to the Iceberg export's `git_access` table.

### 2.3 Refusals, in Hagane

- **The `refusals` middleware** (built in slice 2). It sits just outside `authorize`, so it sees what `authorize`, `agentPolicy` and the handlers refuse: every 401, 403 and 429, and the 404s `authorize` gives for a repo or org the caller can't see. A handler's own 404 (no such issue) comes after `authorize` let the request through, and isn't a refusal. The signal has the operation, status, problem code, method, and the org and repo the path names.
  - **Whose it is:** the caller's enterprise. For an anonymous caller, the enterprise of the org the path names; with neither, it isn't recorded. A caller from another enterprise is recorded in both: the caller's copy says who, and the target's says only that someone foreign probed it (`foreign: true`, no principal or credential).
- **`bearerAuth`.** A 401 has no principal. The signal carries the address and a hash prefix of the presented token, the first 8 hex characters of its SHA-256. That is enough to group probes with one stolen token, and too little to reverse. The path's org, read before routing, says whose it is.
- **The rate limiter.** A 429 is an `api.refused` signal at most once a minute per caller and class. A flood is one signal a minute, and the audit log's hourly `rate_limit.exceeded` count sits beside it.
- **Why, without `hagane.refusal`.** The design had `hagane_sso_satisfied` say why it refused in a transaction setting. It wasn't needed: `authorize` already answers with the reason's own problem code (`sso_required`, `ip_not_allowed`, `token_policy`), and the code goes in the signal.
- **The policy hook and secret scanning** tell gitdb why they refused, and gitdb records the refusal in `git_access`. A rejected push that contained a Hagane token also raises a finding at once (§4.3, `leaked-token-push`).
  - *As built (00625, 2026-12-29):* the hook's scan for live Hagane tokens tells the server (`authz.Leaks`), which writes a `git.refused` signal with reason `leaked_token` for each live API, bot or agent token in the push (`hagane_live_token_ids`), naming it in `leaked_credential_id`, with the file, line and redacted token. gitdb's own record of the refusal (reason `policy`) still comes through the stream. SCIM, job and registration tokens are refused the same, but have no signal: they aren't credentials that freeze.
- **Enumeration's targets** (as built, 2026-12-29). Each `api.refused` names what was refused in `detail.target`: `repo:<owner/name>`, else `org:<login>`, else `user:<login>`. A 404 for a user the path names (`/users/{login}...`) is recorded too, though it's the handler's: it is what enumerating people gets.
- **In the audit log.** Three refusals also go to `audit_log`, at most one record per principal and rule per hour, as `rate_limit.exceeded` does: `security.refused.ip`, `security.refused.frozen` and `security.refused.trust_boundary`. Those are the refusals an auditor asks about. Slice 2 writes `security.refused.ip`, with the org whose allowlist refused and how many refusals the hour before had; the other two come with freezing and agents.

### 2.4 Storage: a database of its own

The signals live in `hagane_signals`, a database on the same Postgres instance by default (`HAGANE_SIGNALS_DATABASE_URL`, defaulting to Hagane's URL with the database name changed).

Why a separate database:
- **Volume.** A busy enterprise produces millions of `git.access` and `credential.use` rows a day. Their vacuum, WAL and backups shouldn't share Hagane's.
- **Retention is dropping partitions.** That's cheap in a database where nothing references the rows.
- **It can move.** An operator can point the URL at another instance, or later at a column store, without touching Hagane's schema.
- **Separate migrations** (`internal/signals/migrations`, numbered from 0001). They don't compete for Hagane's numbers, as Codeboard's don't.

The schema:
- **One table, `signals`,** partitioned by day on `at`, with `class` as a column. Indexes cover (enterprise, principal, at), (enterprise, credential, at), (enterprise, org, at) and (enterprise, class, at).
- **Row-level security by `enterprise_id`,** as in Hagane's database. The app role only inserts and selects.
- **Pseudonymous.** Rows hold principal ids, never logins or emails. Names come from Hagane's database at read time, so erasing a person (crypto-shred, legal hold permitting) leaves their signals unattributable without rewriting them.
- **Retention.** Per enterprise, `signals_retention_days`, default 90, at least 30. A daily job drops whole partitions once every enterprise in them has passed its retention, and deletes the rest by enterprise. Legal hold stops both, as it stops audit pruning.

**Writing.** Signals are batched: each process queues them and writes them once a second or every 1,000 rows, whichever comes first.
- A batch goes in through `signals_insert(jsonb)`, a SECURITY DEFINER function, not COPY: COPY doesn't work under row-level security, and the app role then needs no INSERT of its own. It can't update or delete.
- gitdb's stream is written directly, batch by batch, before its cursor moves, so a crash writes a batch twice rather than losing it.
- A request never waits on the write.
- If the queue fills (Postgres down), signals are dropped and counted (`hagane_signals_dropped_total{class}`), and an alert fires.
- Detection doesn't depend on the write: in-line counters are in Valkey (§4.2).
- The three refusals that are also audited (§2.3) are written in their own transaction, so they don't depend on the signal path.

### 2.5 Integrity

Signals aren't chained row by row, which is what makes the volume affordable. Each hour a job writes a `signals.anchored` audit record for each enterprise, giving:
- the hour;
- the row count per class;
- a SHA-256 over the hour's rows in id order.

An hour means the rows *recorded* in it (`recorded_at`, the database's clock), not the rows that happened in it. A late row, such as one from a gitdb stream that was behind, lands in the hour it was written, so an hour that's anchored never changes. The job anchors an hour a minute after it ends, and resumes from its cursor (`signals.anchor`) after downtime.

The audit record is chained and anchored to S3 like any other, so tampering with an hour of signals shows up as a mismatch. Verification (`verifyEnterpriseSignals`) recomputes the hashes.

### 2.6 Delivery

- **Audit streams** carry `classes`, defaulting to `audit` only (00144).
  - An enterprise adds signal classes (`git.access`, `git.refused`, `lfs.download`, `registry.pull`, `archive.download`) to send those as well. They go to the same endpoint with the same HMAC signature, or to Splunk HEC with sourcetype `hagane:signal`. A stream may carry signals alone.
  - Each signal is an OCSF 1.3 API Activity event (class 6003, activity Read):
    - `actor.user` is the principal, `actor.invoked_by` the human an agent acted for, `actor.session` the credential;
    - `src_endpoint.ip` and `http_request.user_agent` are where the request came from and what sent it;
    - `resources` is the repo;
    - `status` and `status_detail` give the outcome;
    - the Signal's `detail`, its org and the enterprise go under `unmapped`.
    A batch of signals carries `X-Hagane-Content: signals` and `X-Hagane-Signal-Range` in place of `X-Hagane-Seq-Range`.
  - Signals are read from the signals database in the order they were recorded, a minute behind now, as the anchor reads them. Each stream keeps its place (`signals_at`, `signals_id`), starting when it first carries a signal class: signals aren't backfilled.
  - A stream without `audit` still moves past each audit record unsent, so audit retention never waits on it.
  - Findings (slice 3) will go as OCSF Detection Finding 2004, and sign-ins (slice 2) as Authentication 3002.
  - **As built (00181, 2026-12-25):** three more classes, `api.refused`, `credential.use` (as OCSF Authentication 3002, activity Logon) and `security.finding` (Detection Finding 2004).
    - Findings are read from Hagane's own database by when they were raised (`security_findings.raised_at`), with their own place on the stream (`findings_at`, `findings_id`), starting when the stream first carries the class.
    - A batch carries `X-Hagane-Content: findings`; Splunk's sourcetype is `hagane:finding`.
    - The enterprise's security settings link to Audit storage, where the classes are chosen.
- **The Iceberg export** (siem-export.md) reads `hagane_signals` with its own cursor. It needs no change to this design.

## 3. Mapping

### 3.1 Sightings

A **sighting** is one place a credential is used from. Each one is identified by:
- the credential;
- the network: the address truncated to /24 for IPv4 or /48 for IPv6;
- the ASN;
- the user-agent family (`git/2.x`, `Go-http-client`, a browser family and its major version).

The table `sightings` lives in the signals database, one row per (credential, network, ASN, UA family), with:
- `first_seen`, `last_seen`, a count;
- the last full address (kept for the signal retention, then cleared).

A principal's profile is the union of its credentials' sightings. Profiles are kept in a view, not stored.

- **Learning.** A credential is learning for its first 7 days or first 50 uses, whichever is later. While a credential is learning, no rule that keys on newness fires for it. A credential unused for 30 days goes back to learning, but the wake-up itself is a signal (§4.3, `dormant-credential`).
- **In-line check.** `authenticate` already reads the credential. It looks the sighting up in Valkey (`hagane:sight:<cred>`, a set of network/ASN/UA keys with a 30-day TTL), with the database as the source of truth. The lookup is one round trip, and the token-policy limiter already makes one per request, so the two are pipelined.
- **As built (slice 2).** Simpler than the above, and enough until slice 3's rules need newness in-line.
  - `bearerAuth` and `sessionAuth` write a `credential.use` signal when (credential, network, ASN, UA family) is new to the process this hour, and then new to every replica this hour, through the rate limiter's Valkey (one round trip, only on the process's first sight of the key in the hour).
  - `signals_insert` keeps `sightings` from those rows. So `seen` counts hours seen in, not uses, and slice 3's "first 50 uses" becomes 50 hours seen.
  - Retention clears `last_ip` from sightings last seen before the enterprise's signal retention; a legal hold keeps it. The network stays.
- **As built (SSH keys, 2026-12-29, Hagane 00623).** SSH keys are sighted from gitdb's git access stream, which names the credential each record authenticated with (a user key's `gitdb_id`).
  - The consumer writes `credential.use` for a user's key (`credential_kind: ssh_key`) when its place is new for the key in the record's hour, or when the use wakes a key unused for 30 days (`dormant_days`). So `signals_insert` keeps its sightings as for tokens, and the summary's sparkline counts it.
  - The place is the client's network, the ASN, and the SSH client's software and major version as the user-agent family (`OpenSSH/9` from `SSH-2.0-OpenSSH_9.6p1`).
  - Its org and repo are the repo's, so an org's signals show its members' keys used on its repos.
  - The key's `git.access` and `git.refused` signals carry its id as `credential_id`, so repo-fan-out and refusal-burst count, and freeze, the key.
  - Fetches, clones and pushes that committed all count. A refusal of the key itself (`unauthenticated`) doesn't; a refusal after it authenticated (`forbidden`) does, as an API 403 does for a token.
  - `user_ssh_keys.last_used_at` is the stream's last sight of the key. It lags the use by as long as the stream does, and it's shown on your keys and to owners.
  - New-network, dormant-credential and impossible-travel read the key's uses as any credential's. A key added before 00623 learns from when sighting began (`sighted_since`), not from when it was added, or every old key's first place would look new. Its wake-up shows only once it has been seen once: older keys have no last use.
  - Hosting-asn still matches tokens and sessions only: a key used from a cloud is often a CI runner's, which is no surprise.
  - Findings about a key name it in `credential_id`, read from the finding's group, because `security_findings.credential_id` references `credentials` only.
  - Not sighted: deploy keys (a repo's, with no person to show them to), SSH certificates, and gitdb's own tokens (no credential id in the record; their user's other credentials are sighted).
- **As built (other paths, 2026-12-29).** Three more ways a credential is used never passed through `bearerAuth`, so they wrote no `credential.use`:
  - an API token used as git's password over HTTPS: the git proxy trades it for a git token, and now sights it as `bearerAuth` would (`exchangeAPIToken`);
  - LFS, and the npm, PyPI, Maven and OCI registries, which authenticate on their own: a download there (`lfs.download`, `registry.pull`) sights its credential, from the signal's address and user agent, when the caller presented a Hagane credential (not a git token Hagane signed, nor a deploy key);
  - a download that came through the API (archives, release files) was sighted already, and isn't again.
  The gates are `bearerAuth`'s, so a place is written once an hour whichever path used it.
- **Signing keys aren't sighted.** A commit is signed on the signer's own machine, and the forge sees only the push, made with some other credential, perhaps by someone else (a merge carries others' signed commits). The push's place is the pushing credential's, which is sighted. Your security page lists signing keys among your credentials, with no places or sparkline, so you can remove one from there.

### 3.2 ASN and geolocation

- **The data:** MaxMind-format (`.mmdb`) files the operator provides. `HAGANE_ASN_DB` is required for ASN rules; `HAGANE_GEO_DB` is optional.
  - Hagane reopens a file when it changes. The forge operator can fetch updates for connected installs. Air-gapped installs copy the file in.
  - Hagane ships no database: licences vary, and the operator chooses. The docs name DB-IP Lite (CC BY 4.0) and IPinfo Lite, both free in `.mmdb` format, and MaxMind GeoLite2 (licence key).
- **ASN is always resolved** when a file is configured. The ASN's organisation name is shown, and some ASNs are tagged as hosting, VPN or Tor:
  - hosting and VPN from a list the operator can supply (`HAGANE_ASN_TAGS`), with a small built-in default of the large clouds;
  - Tor from the exit list, if supplied.
- **Geo is per enterprise:** `geo: off | country | city`, default `off`. With it off, `country` and `city` are never stored, not just hidden. Turning it on applies from then on; it is not retroactive.
- **Without an ASN file,** the rules that need ASN fall back to the network prefix, which is noisier, and the security pages say so.
- **As built (slice 2):** `internal/geoip` reads MaxMind's and DB-IP's layouts and IPinfo Lite's (whose one file has the ASN and the country), checking the files once a minute and reopening one replaced by rename.
  - `HAGANE_ASN_TAGS` is `<asn> hosting|vpn` a line; `HAGANE_TOR_EXITS` is the Tor Project's exit list, or one address a line.
  - Each signal gets `asn`, and in `detail` `asn_name` and `network_tags`; `country` and `city` only at the enterprise's level.
  - The settings are `GET` and `PATCH /enterprises/{e}/signals/settings`: `retention_days`, `geo`, and `org_owners_see_addresses` (default on; off, an org's owners see the network, not the address). They also say whether the forge has each database.
- **As built (city, 2026-12-25):** at `city`, a signal also gets `lat` and `lon`, rounded to a tenth of a degree (about 10 km). Sightings keep the city and that point (signals 0004), and clearing the addresses clears them too.
  - The security pages draw them on a world map: Natural Earth's 1:110m land, public domain, drawn as one SVG path in the SPA. No tiles, and nothing is fetched from anyone else.

## 4. Detection

### 4.1 Rules

A rule is data, whether built in or custom:

| Field | Meaning |
|---|---|
| `id`, `name`, `description` | `builtin/repo-fan-out`, or an enterprise's own id |
| `kind` | `threshold` (count of matching signals), `distinct` (count of distinct values of a field), `first_seen` (a value not in the baseline), `sequence` (signals in order within the window) |
| `match` | signal classes and field conditions (`class: git.access`, `kind in [clone, fetch]`, `outcome: allowed`) |
| `group_by` | `principal`, `credential`, `source_ip`, `run`, or `org` |
| `field` | for `distinct`: the field counted (`repo`); for `first_seen`: the baseline compared (`network`, `asn`, `country`, `ua_family`) |
| `window`, `threshold` | such as 1 hour and 50 |
| `steps` | for `sequence`: the ordered matches |
| `severity` | low, medium, high, critical |
| `response` | `notify`, `step_up`, `throttle`, `refuse`, `freeze_credential`, `freeze_principal` (§5) |
| `mode` | `off`, `notify` (raise the finding, take no action), `enforce` |
| `exclusions` | principals and credentials it never fires for (a mirror bot, a backup job) |

The shape is a subset of Sigma's correlation rules:
- `threshold` is `event_count`;
- `distinct` is `value_count`;
- `sequence` is `temporal_ordered`.

So a rule can be exported as Sigma, and a Sigma correlation in that subset imported (§4.4).

**Layers.** Rules exist at instance (built-in), enterprise and org level, and an enterprise's setting for a built-in rule is enforced, default or delegated, as with every policy:
- an enterprise can tighten a built-in's threshold or mode, or delegate it to orgs;
- an org's rules see only signals with its `org_id`;
- the most restrictive mode wins.

### 4.2 Where rules run

A rule runs in one of two places, depending on its kind:
- **In-line,** in the request, before the answer. This covers `threshold` and `distinct` grouped by principal, credential, address or run, and `first_seen` on a credential.
  - Counters live in Valkey: an integer per window bucket for `threshold`, and a HyperLogLog per window bucket (`PFADD`/`PFCOUNT`) for `distinct`, so 10,000 repos cost 12 KB.
  - The window slides over one-minute buckets.
  - The check runs where the request is already authorized: `authorize` and `agentPolicy` for the API; for git, the AuthzProvider's `CountExchange`, which gitdb asks before each exchange while a rule is in force for the caller (§4.5).
  - An in-line rule can refuse the request that crosses the threshold, not only the next one.
- **Streaming,** in a worker (`RunDetect`) over the signal writer's output. This covers `sequence` rules, `org` grouping, and anything that needs more than counters.
  - The worker is fed by Valkey streams (`XADD` per batch, one consumer group). Without Valkey it reads the signals table by id.
  - It can't refuse the request that matched, but it can freeze, which stops the next one.

Without Valkey, in-line counters are per process. That makes thresholds looser by the number of replicas, so the security pages say so, and `hagane_cache_errors_total` already alerts.

*As built (2026-12-29, no migration):*
- **Which rules.** A rule is in-line (`detect.Rule.InLine`) when it's `threshold` or `distinct` and every limit counts by principal, credential or address: of the built-ins, `repo-fan-out`, `refusal-burst` and `token-probe` (and `bulk-publicise` and `dormant-credential`, which no check site reads or whose response is `notify`), and the custom rules of that shape. Only a limit whose response acts at once (a freeze, `throttle`, `refuse`) is counted in-line. `first_seen` stays streaming: it needs the sightings in the signals database.
- **Only in `enforce`.** A rule in `notify`, as every built-in is by default, only raises a finding, which the detector does a few seconds later. So with the defaults no request costs a Valkey call. A process reads the rules a minute at a time (dropped at once when they change through it) and checks a signal only if its class is read by an in-line rule that enforces for some enterprise: a map lookup.
- **Counts.** `internal/detect/counter`. In Valkey, under `hagane:sig:il:{<rule>/<limit>/<kind>/<enterprise>/<group>}:<bucket>`, all of one group's keys in one hash tag, an `INCR` or `PFADD` per bucket and one Lua script per limit, every limit of a signal pipelined in one round trip (500 ms at most). A window is 30 buckets of a thirtieth of it, at least a minute (10 minutes is ten one-minute buckets, an hour 2-minute ones, a day 48-minute ones), not one-minute buckets: a day's `PFCOUNT` reads 30 keys, not 1,440. A `crossed` key says when the window last reached its threshold, so a crossing is raised once a window. Without `HAGANE_VALKEY_URL`, the counts are the process's (`counter.Memory`).
- **Where.** Hagane's downloads (archives and release files, LFS batches) before they're sent, the API's refusals (`api.refused`, from the `refusals` middleware and `bearerAuth`'s 401), and git, exchange by exchange (§4.5, as built 2026-12-29). Registry pulls and the after-commit signals (`repo.created`, `repo.exposed`, `credential.created`) aren't checked in-line.
- **Refusing.** A limit at or over its threshold refuses the request: 429 `security_throttled` with `Retry-After` the window when every such limit throttles, else 403 `security_refused`, naming the rule, count and window; over git, the check's reason. The window's first crossing raises the finding and responds as the detector would (freeze, throttle; `refused` for `refuse`, or for a throttle with no rate limits), apart from the request, as the request's transaction may hold the row a freeze writes. The detector still reads every signal and adds to that finding (`hagane_raise_finding` keeps one per rule, group and window); it now tells its sequences of a finding it adds to as well as one it raises, so `credential-after-risk` follows a finding raised in-line. A download refused in-line is recorded with outcome `refused` and `detail.refused`, so the detector doesn't count it as made.
- **Valkey failing.** As the trust boundary: a request an enforcing in-line rule would count is refused with 503 `security_rules_unavailable` (over git, Unavailable). A request refused already (an `api.refused` signal) stays as it was, with `hagane_cache_errors_total{use="inline_rules"}`, and the detector reads its signal. It never falls back to the process's counts once Valkey is configured.
- **Cost.** A signal no enforcing in-line rule counts costs no counter call and no allocation (`TestCheckInLineAllocs`, `TestCheckInLineCost`); one that some do costs one call, for all its limits.

### 4.3 Built-in rules

Defaults for every enterprise. Thresholds are starting points, to be tuned against our own instance before the first customer (slice 3).

| Rule | Kind, group, window | Default threshold | Response, mode |
|---|---|---|---|
| `repo-fan-out` | distinct `repo` of `git.access` clone/fetch, `archive.download`, `lfs.download` per principal **and** per credential | 50 repos / 1 h; 200 / 24 h | freeze credential, enforce |
| `bulk-publicise` | threshold of `repo.visibility` changes to public, repo transfers out of the org, per principal | 3 / 1 h | freeze principal, enforce |
| `create-then-publicise` | sequence: `repo.created` then visibility public, same repo | 10 min | refuse in-line (the visibility change asks for step-up), enforce |
| `workflow-first-write` | first_seen: a push touching the workflow directories (`actions.WorkflowDirs`: `.forgejo`, `.gitea` and `.github` workflows) by a principal that never has in this repo | | notify |
| `workflow-spray` | distinct `repo` of pushes touching workflow files with the same blob, per principal | 5 repos / 1 h | freeze principal, enforce |
| `release-tag-moved` | an update to an existing `refs/tags/*` to a commit no protected branch reaches; or 5 tags moved / 10 min | 1 | notify (rulesets block it when configured) |
| `new-network` | first_seen `asn` (else `network`) for a credential past learning | | notify; step-up for sessions |
| `hosting-asn` | first_seen `asn` tagged hosting, VPN or Tor, for a person's token or session | | notify |
| `dormant-credential` | a credential used after 30 days unused | | notify |
| `credential-after-risk` | sequence: a medium-or-higher finding, then a new token, SSH key, signing key or deploy key by the same principal | 6 h | freeze credential (the new one), enforce |
| `refusal-burst` | threshold of `api.refused` and `git.refused` per credential; per address for anonymous | 100 / 10 min per credential; 300 / 10 min per address | throttle (credential: freeze), enforce |
| `token-probe` | distinct token-hash prefixes in `api.refused unauthenticated` per address | 20 / 10 min | throttle the address, enforce |
| `enumeration` | distinct orgs or repos listed (`api.read` list operations) per credential | 100 / 1 h | notify |
| `leaked-token-push` | a push refused for carrying a live Hagane token | 1 | freeze that token (revoke a Shared Signals receiver's), enforce (and the push stays refused) |
| `agent-trust-boundary` | §6 | | refuse in-line, enforce |
| `agent-fan-out` | distinct `repo` per run | 20 | refuse in-line, enforce |
| `impossible-travel` | needs geo `city`; two sign-ins further apart than 1,000 km/h | | notify, off unless geo is on |

*As built (2026-12-25):*
- `impossible-travel` is a rule kind of its own (`travel`): two located `credential.use` signals of a person more than 500 km apart, faster than the threshold in km/h (1,000), within a day. Its finding says from where to where, how far and how fast. notify.
- `agent-trust-boundary` and `agent-fan-out` are kind `boundary`, checked as each agent's call is made (§6); the detector reads nothing for them. They are in the rules list, and their mode, threshold and exclusions are set there. Unlike the detector's built-ins they start in `enforce`, as decided ("refuse by default").

*As built (2026-12-29, 00625):* the rules slice 3 left out, all shipping in `notify` with the recommended modes above.
- `workflow-first-write`: first_seen of the repo in `workflow.changed`, per principal, medium. Known means the principal has an earlier `workflow.changed` in that repo (within the signals' retention), or a dismissed finding made it known. The ref stream has no credential, so a first_seen over repos needs none. A repo's first push, which brings its history, counts every workflow in it, so a new repo with CI raises one; Hagane's own writes for no one (imports, mirrors) raise nothing.
- `workflow-spray`: distinct repos of `workflow.changed` per principal **and blob** (a limit's `by`, which Sigma exports as a second `group-by` field), 5 / 1 h, high, freeze principal.
- `release-tag-moved` is two rules, as one rule has one match: `release-tag-moved` (a move with `reachable: false`, 1 / 1 h per principal, high) and `release-tag-burst` (any 5 moves / 10 min per principal, medium). Both notify. "No protected branch reaches it" is read as the default branch not having the commit, as the branches API marks the default branch protected; a tag gitdb can't compare has no `reachable`, and raises only the burst.
- `leaked-token-push`: threshold 1 / 24 h per principal and leaked token, high, freeze credential. The rule's `CredentialFrom` points the finding, and the freeze, at the leaked token, not the pusher's. The push is refused whatever the mode. A Shared Signals receiver's token (`hgssf_`, step-up-ssf-dbsc.md §2) is no principal's credential: a second limit counts it by `leaked_ssf_receiver_id`, and enforcing, the response revokes that token (finding response `revoked_ssf_token`; 00636) rather than freezing anyone.
- `enumeration`: distinct `target` of `api.refused` with code `not_found` or `forbidden`, 100 / 1 h per credential and per anonymous address, medium, notify. It follows the brief to read refusals rather than `api.read` list operations, which aren't recorded.
- Findings' evidence carries each rule's `Evidence` keys (ref, path, blob, before, after, token...), and a summary's repo ids are named (owner/name) for the reader who may see them: repo-fan-out's too.
- `workflow-first-write` has no Sigma form (first_seen); the others export.

A **freeze from a built-in rule** is the default response, as decided. Every freeze is reversible (§5.2), and an enterprise can set any rule to `notify` while it tunes. Exempt by default:
- job tokens (bounded by their run);
- Hagane's own workers;
- importers' service principals, for `repo-fan-out` during an import.

### 4.4 Custom rules

- `GET`/`POST /enterprises/{enterprise}/security/rules`, `GET`/`PATCH`/`DELETE .../rules/{id}`, and the same under `/orgs/{org}`. A built-in rule appears in the list and can be patched (threshold, mode, exclusions), but not deleted.
- `POST .../rules/{id}/test` runs a rule over the last 7 days of signals and reports what it would have raised, without raising anything. This is the tuning loop.
- `GET .../rules/{id}/sigma` exports a rule as Sigma; `POST .../rules?format=sigma` imports one. Imports outside the subset are refused with what wasn't understood.
- **MCP:** these are ordinary operations, so they are in `mcp/tools.json` like every other. Their `x-agent` setting:
  - reading and testing rules is `allow`;
  - creating, changing and deleting rules is `approve`: the agent's human approves each change, with the usual digest-bound approval;
  - an agent can draft and tune detections, but only a person puts them in force.

*As built (00182, 2026-12-25):*
- A custom rule is a definition in the built-ins' shape: kind (threshold, distinct, first_seen of `asn`, sequence, travel), what it matches (classes, principal kinds, detail values), a field to count, one to eight limits (a window of a minute to a week), severity and response. `detect.Compile` checks it and says everything wrong with it at once. Rules are kept in `security_rules`, with mode and exclusions. An org's rule reads only the org's signals, and only the org changes it; the enterprise sees it.
- The detector loads them once a minute. A rule that changes starts its counts again.
- The test runner is `POST .../rules/test`, not `.../rules/{id}/test`, because it also tries a draft that isn't saved: a saved rule's id with thresholds to try, or a definition. It runs an engine of its own over the last 1–30 days (7 by default; at most 200,000 signals, the oldest first) and returns what it would have raised: at most 50, the newest.
- Sigma is `GET .../rules/{id}/sigma` and `POST .../rules/sigma`, not `?format=sigma`. A rule goes out as base rules (logsource product `hagane`, category `signals`) and one correlation (`event_count`, `value_count` or `temporal_ordered`) for each limit. What Sigma has no field for goes in tags (`hagane.response.*`, `hagane.anonymous`). first_seen and travel rules, and sequences that start with a finding, have no Sigma form.
- 14 operations, enterprise and org. The security pages try, tune, export, import and delete rules; the org page does so for the org's own rules.

### 4.5 gitdb and in-line git rules

gitdb caches `Check` answers per principal, repo, op and address, so Hagane sees only the first fetch of a repo in the TTL.
- That's enough for `repo-fan-out`, whose `distinct` counter needs only one sighting per repo.
- It isn't enough for `refusal-burst` over git. That rule is fed from gitdb's own refusals in the `git_access` stream, so it runs in streaming mode for git.
- Freezing a principal or credential sends a `Watch` invalidation for that principal, so gitdb stops serving it at once. It doesn't wait for the cached answer to expire.

*As built (2026-12-29, no migration; gitdb's `CountExchange`, M5.A1 "counted exchanges"):* the first in-line build counted gitdb's role answers, which gitdb caches, so a threshold over `git.access` saw one clone a TTL: it undercounted while it enforced. Not caching the answers wouldn't have made it exact either: a role is asked once per HTTPS request and once per SSH session, while `git_access` (what the detector counts, and what a rule's test runs over) records one row per exchange, with its kind. So gitdb now counts exchanges, not roles:
- **Marking.** While a rule that counts `git.access` (in-line, a limit that acts at once) enforces for the caller's enterprise, Hagane marks the role answer it gives (`count_exchanges`; `GitCounting`). The answer is cached as before, with its mark, so the role costs no more. Hagane's own account isn't marked; an anonymous caller is, and counted by address. With no such rule in force anywhere, a `Check` costs a map lookup more than it did, and no exchange costs anything: gitdb asks nothing (`TestInLineGit` counts the calls).
- **Counting.** For a marked answer, gitdb asks `CountExchange` before each exchange it admits, never from a cache, with the kind, service, transport, wants and haves, protocol and user agent `git_access` will record: an advertisement, ls-refs, clone or fetch (each POST of an HTTPS negotiation, each v2 SSH command, a v0 SSH session held at its `done`), and a push right before it commits. Hagane maps it to the `git.access` signal the stream's record will be, less bytes and duration, and checks it in-line (`GitExchange`). So the in-line counts are the detector's, exchange for exchange, and `repo-fan-out`'s `kind in [clone, fetch]` no longer counts a push or an `ls-remote`.
- **Refusing.** A limit at or over its threshold refuses that exchange: over HTTPS an `ERR` packet with the rule's reason (git prints "remote error"), over SSH the reason on stderr, for a push the commands' report. gitdb records it as refused (reason `security_rule`), so the detector reads a `git.refused`, as for a download refused in-line.
- **Failing closed.** Counts that can't be made (Valkey failing) refuse the exchange as retryable (gitdb: 503 over HTTPS, "authorization is unavailable, retry" over SSH). A gitdb that doesn't say it counts exchanges (`CheckRequest.counts_exchanges`) is answered Unavailable when its caller would be marked, rather than let in uncounted.
- **Not in-line.** A rule matching `git.access` on what's known only after the exchange (`bytes_in`, `bytes_out`, `duration_ms`) stays streaming: an in-line count, made before, would miss what it matches. `git.refused` is still the stream's, as above.
- **When rules change.** A change through the API sends `NOTIFY hagane_authz {"all":true,"rules":true}` in its transaction: every replica drops its copy of the rules, and gitdb its cached answers, so the next ones are marked as they should be. A replica that reads the rules again and finds where git is counted changed (through a path that sent no notice, or after a race with the notice) sends `{"all":true}` itself. So a rule put in force counts git at once through the replica it was changed on, and within a minute and a TTL everywhere.

## 5. Findings and responses

### 5.1 Findings

`security_findings`, in Hagane's database:

| Column | Meaning |
|---|---|
| `id`, `enterprise_id`, `org_id` | `org_id` when the rule is an org's, or every signal is in one org |
| `rule_id`, `severity` | |
| `principal_id`, `credential_id`, `run`, `source_ip` | who, as far as known |
| `first_at`, `last_at`, `count` | a finding is updated while the rule keeps matching, not raised again: one per (rule, group key) per window |
| `evidence` | the signal ids, up to 100, and a summary (repos touched, networks) |
| `response` | what was done: notified, refused, froze credential X |
| `state` | `open`, `dismissed` (false positive), `confirmed` (a real incident), `resolved` |
| `decided_by`, `decided_at`, `note` | |

- Every change is audited: `security.finding.raised`, `.dismissed`, `.confirmed` and `.resolved`. The raise is written by the detector as actor `hagane`.
- **Dismissing a `first_seen` finding** adds the value to the baseline (the network becomes known), so the same thing doesn't fire again.
- **Notifications** go through the existing notification path: the enterprise's owners, the org's owners for org findings, and **the person concerned**, so a stolen token's owner hears about it. Agents' findings go to their human. Email follows each person's email settings, and high and critical findings also send email when settings are link-only.
- Findings go to the audit streams when the enterprise adds the `findings` class.

### 5.2 Responses

| Response | Effect |
|---|---|
| `notify` | the finding and its notifications, nothing else |
| `step_up` | a session must sign in again at the IdP (`prompt=login`, `max_age=0`), meeting the provider's minimum `acr`, before the operation; the SPA shows why. A token request is refused with `step_up_required`, and the person is notified |
| `throttle` | the principal's or address's rate-limit bucket is cut to a tenth for the window, through the limiter on main |
| `refuse` | this request fails: 403 `security_refused`, naming the finding |
| `freeze_credential` | the credential stops working until unfrozen |
| `freeze_principal` | the principal and all its credentials stop working until unfrozen, and so do its agents |

**Freezing.** New columns record it:
- `frozen_at`, `frozen_by` (a finding or a person) and `frozen_reason`, on `principals` and on `credentials`;
- a table, `org_freezes` (org, principal or credential, by, reason), for freezes scoped to one org.

How a freeze takes effect:
- **Enterprise scope:** `hagane_authenticate` refuses a frozen credential or principal everywhere. The API answers 403 `frozen`, with a link to the security page (below), not a bare 401, so the person knows what happened and whom to ask.
- **Org scope:** an org owner can only freeze within their org. `hagane_sso_satisfied` refuses the principal in that org's resources, as an IP allowlist does, and gives the reason in `hagane.refusal`.
- **gitdb** gets a `Watch` invalidation at once.
- **A frozen person can still sign in,** but only to their security page and the appeal (below). Every other operation is refused. That way a freeze is never a lockout with no explanation.
- **Lifting a freeze:**
  - Enterprise owners lift any freeze; org owners lift their org's.
  - Lifting is audited (`security.unfrozen`), and the finding moves to `resolved` or `dismissed`.
  - A credential frozen as stolen should be revoked, not lifted: the page offers both, and suggests revoking.
- **From the CLI** (built 2026-12-29): `hagane freezes list <enterprise> [--json]` lists every freeze (the principal, a token, session or SSH key, or one org's), by whom or which finding, and why; `hagane freezes thaw <enterprise> <login> [--credential <id>] [--org <org>] [--dismiss] [--note <text>]` lifts one, as an owner's unfreeze does (a principal's thaw takes its org freezes too), and resolves (or dismisses) the finding that froze it. It connects as the schema owner (`HAGANE_MIGRATE_DATABASE_URL`), for when no owner can: theirs are frozen, or their IdP is down. Each thaw is audited as `security.unfrozen`, operation `cli`, actor kind `operator`. gitdb and every Hagane hear of it through the tables' triggers.
- **SCIM deactivation and erasure** override a freeze, as they override everything.
- **An appeal:** the frozen person can send one message to the owners from the security page (`POST /user/security/appeal`), which notifies them.

**Owners managing members' credentials** (answered yes, research §9.3):
- `GET /orgs/{org}/members/{login}/credentials` lists a member's sessions, tokens, SSH keys and signing keys. Org owners see those that reach the org. Enterprise owners see all of them.
- `DELETE .../credentials/{id}` revokes one.
- `POST .../freeze` and `.../unfreeze` handle the member, and `POST .../credentials/{id}/freeze` handles one credential.
- All are audited, and `x-agent: deny`: agents never freeze, lift or revoke.

## 6. Agents: the trust boundary

The lethal trifecta is private data, untrusted content and a way out. Hagane mediates every call an agent makes, so it can remove the way out at the moment of use.

**Taint, per run.** `agentPolicy` keeps a small state for each run (agents' credentials always carry `run`; one without is keyed by credential), in Valkey with a 24-hour TTL:
- `untrusted`: set when the run reads content written by someone outside the agent's human's org, in a repo the agent's org doesn't own. That covers issues, pull requests, comments, reviews, discussions, release notes and files of such repos. Operations whose responses carry user-written text are marked `x-agent-taint: untrusted` in the spec, and specgen checks the marking.
- `private`: the set of owners (orgs, users) whose non-public data the run has read. Any read of a private or internal repo, a confidential issue, or a secret-scanning finding adds the owner.

**The rule.** When a run has both `untrusted` and a non-empty `private`, any write whose audience is wider than every owner in `private` is refused with 403 `trust_boundary`:
- a write to a public repo, or to another owner's repo;
- a comment, pull request or issue there;
- a gist or a release;
- a visibility change.

The refusal names what tainted the run and what it read. It is also a finding (`agent-trust-boundary`), an `audit_log` record, and a notification to the agent's human.

**Overriding it.** The human can approve the refused call through the existing approval flow: the 403 carries an `approval_id`, as `x-agent: approve` does, and the agent repeats the identical call. The approval is for that call only, not the run.

**Scope fan-out.** `agent-fan-out` refuses a run's 21st distinct repo by default. A run that declares its repos when its token is minted (`repo_ids`, which agent tokens already take) is bounded by them anyway, so fan-out is for runs minted without a repo list.

**Outside agents.** Agents on other platforms (Claude Managed Agents and others) reach Hagane with workload authorization grants ([WAG](wag.md)). Each one is an agent principal of its own, with a sponsor, so everything here applies to it. Their taint is kept per agent rather than per run, since their sessions share a token.

*As built (00183, 2026-12-25):*
- **The run's state** is in Postgres (00189: `agent_runs`, with the owners it read and the repos it called), written by the worker apart from the request, so a refused call's rollback keeps it. It is kept for a day from its last change. It was in Valkey at first (00183), which failed open: a run that read during an outage came out looking clean. Now if the state can't be read or written, the agent's call is refused (503 `trust_boundary_unavailable`), reads included, since a read that can't be recorded isn't answered. The run is the credential's `run` (`credentials.run`): Hagane's agents mint one credential a run, and an outside agent's WAG credentials all carry `wag:<agent>`, so its renewals every 15 minutes stay one run. A credential without a run is a run of its own. The run's findings are grouped by it too.
- **Untrusted:** reads marked `x-agent-taint: untrusted`. specgen requires every read an agent may make with `repo.contents.read`, `repo.issues.read`, `repo.pulls.read`, `repo.actions.read` or `repo.agenttasks.read` to say `untrusted` or `none`; 102 do, 18 of them `none` (labels, branches, environments, emergency overrides and the like).
  - A read taints only when the repo's org isn't one of the agent's person's orgs. People outside an org can write in the org's own public repos, but refusing every agent that works on its own org's public repos after reading a private one would refuse nearly all of them.
  - Search and other reads outside a repo don't taint yet.
- **Private:** any read of a private or internal repo, or of a repo's secret alerts or findings, adds the repo's org. Confidential issues on public repos aren't counted yet.
- **Wider:** a write to anything but a private repo, or an org, whose owner is the only one the run read; any body that sets `visibility` to something other than private; and writes outside repos and orgs, except the caller's own (`self`). A release on such a private repo is as narrow as the repo.
- **The refusal** is a 403 `trust_boundary` or `agent_fan_out` with `approval_id`. Written apart from the request, which rolls back (`hagane_agent_refused`): the approval, the audit record (`security.refused.trust_boundary` or `security.refused.fan_out`), and the finding, marked refused, which tells the agent's person. The 403 is an `api.refused` signal like any other.
  - The person approves it in the approvals queue. The agent repeats the identical call with `Approval-Id`, and only that call goes through.
  - `x-agent: approve` calls already wait for their person, so they are counted but not checked.
- **In notify,** the call is made, and the run has a finding at most once an hour.
- **Fan-out** counts the distinct repos a run calls, refusing the next new one past the threshold (20); a credential with `repo_ids` isn't counted.
- **Your page** shows these findings about your agents with what the run read, where it tried to write, and a link to the refused call's approval.

**What this doesn't cover.** Egress from runners and agents' own hosts. That is the forge operator's (egress policy for agent runs) and the MCP gateway's network. The research's Codecov and tj-actions signals belong there, not here. This design records what agents do through Hagane.

## 7. Seeing it

### 7.1 Your security page

`/settings/security`, a new page in the settings area (`UserSettingsLayout`). It is the place a person goes to answer "is anyone else using my account?", and it should look like it was made for that, not like an audit table:
- **Where you've been signed in from:** networks and providers, as cards with the ASN's organisation ("Deutsche Telekom", "Amazon AWS"), first and last seen, and which credentials. With geo on, a world map with a point per city. This extends the sessions page (00124), which stays the place to sign sessions out.
- **Your credentials and where each is used:**
  - tokens, SSH keys and signing keys, each with its sightings, last use and a sparkline of use over 30 days;
  - a credential used from a network nothing else of yours uses is highlighted;
  - revoke from the same row.
- **Activity:** a timeline of sign-ins, refusals and clones by you, filterable. Fetches by CI on your token are grouped, so the timeline isn't a wall.
- **Findings about you,** with what was done and by whom. While you're frozen, a banner at the top says why and offers the appeal.
- **Your agents:** each agent's runs, repos touched and any trust-boundary refusals.

API: `GET /user/security/sightings`, `/user/security/signals` (cursor, class, since), `/user/security/findings`, `/user/security/summary` (the page's header numbers). These are session-only (`/api/ui`) and `x-agent: deny`, so a token can't read where its owner signs in from.

*As built (slice 4a, 2026-12-25):*
- The page is `/settings/security` (`UserSecurity.vue`). From the top:
  - the freezes and the appeal;
  - four numbers: places, clones and fetches, refusals and open findings;
  - places as cards, grouped by ASN, else by network, with the provider's name and its hosting, VPN or Tor tags;
  - your sessions and tokens, each with its places, a 30-day sparkline, and Revoke;
  - findings about you;
  - activity, filterable, with your agents' as a switch. Runs of like signals (a CI job fetching) show as one line with a count.
- A credential used from a place none of your others were is marked.
- The new operations are `listMySignals` (`GET /user/security/signals`: class, outcome, since, agents) and `getMySecuritySummary` (`GET /user/security/summary`: each credential's hours a day for 30 days, and the counts by class and outcome). Both are session-only and `x-agent: deny`.
- Sightings now carry `asn_name` and `network_tags`, read from the ASN file at read time. `/user/sightings` stays where it was.
- Signals migration 0003 indexes `on_behalf_of`.
- Not built yet:
  - the world map, which waits for city geo;
  - agents' trust-boundary refusals, which come with slice 5.
- *As built (SSH keys, 2026-12-29):* the credentials list is "Your sessions, tokens and keys". SSH keys are in it with their places, last use and sparkline, as tokens are (§3.1), and signing keys with neither, since they aren't sighted. Both can be removed from the same row. `GET /user/ssh-keys` returns `last_used_at`.

### 7.2 Org and enterprise pages

`/organizations/:org/settings/security` and `/enterprises/:enterprise/settings/security`:
- **Findings,** open first, with dismiss, confirm, resolve, freeze and lift.
- **People and agents:** each member's and agent's sightings, credentials and signals. An **org owner sees only what happened in the org:** signals with the org's `org_id`, and sightings of credentials used on the org's resources. A member's personal repos, other orgs and sign-ins aren't the org's. **Enterprise owners see everything** in the enterprise, sign-ins included.
- **Rules:** built-in and custom, their mode, threshold and exclusions, and the test runner (§4.4).
- **Settings:** retention, geo (enterprise only), stream classes, and the works-council setting (below).

**IP addresses** are shown to the person themselves, to enterprise owners, and to org owners for signals in their org. Enterprise owners can turn that last off (`org_owners_see_addresses`, default on).

**Works-council mode** (`per_person_views: off`, enterprise setting):
- People-and-agents views are hidden from owners. Owners see findings only, and a finding's evidence is shown when the owner opens it, which is audited (`security.evidence.viewed`).
- People still see their own page.
- With this mode the system's purpose is detecting compromise, not observing conduct, which is what a works-council agreement can be written around.

*As built (slice 4b, 2026-12-25):*
- The pages are `/enterprises/:enterprise/settings/security` (`EnterpriseSecurity.vue`) and `/:org/settings/security` (`OrgSecurity.vue`). They share their sections (`components/security/`):
  - **Findings:** open, confirmed, dismissed, resolved or all. A finding opens to its evidence and is decided (false alarm, confirm, resolved) with a note. Its person opens in People.
  - **People and agents:** look up a login. Freeze or thaw them, or one credential, with a reason they'll see. Revoke a credential. Their activity shows, the org's only on the org page. Their places show on both pages, the org's own on the org page (see the org sightings note below).
  - **Rules** (enterprise only): mode, thresholds (0 keeps a default) and exclusions. A change made with an agent's session waits for approval.
  - **Settings** (enterprise only): retention, geo, org owners' addresses, and per-person views.
- **Works-council mode** is `per_person_views` (Hagane migration 00174, default on). Off:
  - `listEnterpriseSignals`, `listOrgSignals`, `listEnterpriseSightings` and (later) `listOrgSightings` answer 403 `per_person_views_off`;
  - lists and decisions return findings with their evidence withheld (`summary.withheld`);
  - `getEnterpriseSecurityFinding` and `getOrgSecurityFinding` return the evidence, audited as `security.evidence.viewed`;
  - your own page is unchanged.
- *As built (SSH keys, 2026-12-29):* People's credentials have each one's places and, from the member-credentials lists' new `hours`, a 30-day sparkline. An SSH key's `last_used_at` is filled in.
  - `hours` is there only with per-person views on. It has no addresses, so `org_owners_see_addresses` doesn't touch it.
  - On the org page the places are the org's sightings. `hours` is an SSH key's only, from its `credential.use` signals, which name the repo's org. A token's or session's use names no org, so the org page draws no line for it rather than an empty one.
- Not built yet:
  - custom rules, the rule test runner and the Sigma export (§4.4), which have no API yet;
  - stream classes.

*As built (org sightings, 2026-12-29):*
- A sighting names no org: `authenticate` writes it before the request has resolved one. So the org's are kept apart, in the signals database's `org_sightings` (signals migration 0008): one row per (org, credential, network, ASN, UA family), with the same columns as `sightings`.
- `authorize` writes one once a request on a repo, org or project has passed it, once an hour per place and org (the `sight_org` gate, on the rate limiter's Valkey as `sight` is). Who and where is the request's credential; the enterprise is the org's. An impersonating admin's session and a WAG token write none, as with sightings.
- It goes through the signals writer as a row of the pseudo-class `sighting.org`, which `Store.Insert` sends to `signals_insert_org_sightings`, in the same transaction as the batch's signals. It is never a signal: the detector, streams, the hourly use counts and the enterprise's `sightings` see each use once, as before.
- Retention clears an org sighting's address and city as it does a sighting's (`signals_clear_org_sightings`); a legal hold keeps them.
- `listOrgSightings` (`GET /orgs/{org}/sightings`: actor, limit) is `org.audit.read`, session-only (`x-surface: ui`) and `x-agent: deny`. It answers 403 `per_person_views_off` in works-council mode, and empties `last_ip` unless `org_owners_see_addresses` is on.
- People shows places, as cards with a world map when there are cities, on both pages: on the org page, those of the org.
- *Later the same day (SSH keys branch):* the paths that don't pass through `authorize` write them too, with `sightOrg`'s rules (once an hour a place and org, no impersonation or WAG):
  - an SSH key's use over git, from the git access consumer, which knows the repo and so the org: once an hour a place and org by the record's time;
  - LFS and registry downloads of the org's repos' files and packages (`sightOrgFrom`, from the signal);
  - an API token over git's HTTPS, at the proxy.
- Archives and release files are API operations, which `authorize` covers.
### 7.3 Browser trial (2026-12-29)

The pages were tried in Playwright's Chromium 159 (headless, build 1255) at 1440 px and 390 px, in light and dark. Hagane ran at branch signals-ui-trial (on main 24c41139) with seeded data: 14 days of sightings in five cities, org sightings, SSH and signing keys, findings from all six new rules, and freezes.

- **As designed:**
  - Evidence names repositories rather than ids.
  - The rules list reads "per person and workflow file", and the new rules are in notify.
  - SSH keys have sparklines, and signing keys are marked as having no places of their own.
  - Works-council mode hides places, the map and activity.
  - With `org_owners_see_addresses` off, addresses vanish from org activity.
  - The step-up bar appears for a stale IdP session on a repo webhook, an org webhook, a mirror and a role update, and each 403 also shows inline.
  - Shared Signals streams can be added, paused and removed.
- **Fixed on the branch:**
  - A key's use read "Used a token", and `workflow.changed` and `tag.moved` showed as class names.
  - Finding titles came from rule ids, so "leaked-token-push" was not the rules list's "Token pushed". Findings now carry `rule_name`.
  - Impossible travel's count was the speed in km/h, shown as "6,209 signals". Rows raised before the fix keep it.
  - `/settings/security` was 250 px wider than a 390 px screen, because of key fingerprints.
- **Fixed after, on branch signals-fixes:**
  - Place cards are cities. With city geo, a card is one city on one provider, titled "Berlin, Germany", with the provider and its networks beneath. Without a city it is the provider, as before. A provider spans many cities, and a city many providers. "Only one credential was used from here" still compares providers, so a laptop seen in two cities on one carrier isn't flagged. A credential's "from" list names cities where it has them.
  - `release-tag-burst` lists the tags it moved, not only the last. A threshold rule's `Collect` key gathers a detail value across the window: the first 20 distinct, in order, as `refs`, and how many as `refs_total`. The finding reads "tags: v1.0, v1.1, … and 4 more". The list is the detector's window in memory, so a finding added to after a restart lists only the tags since.
  - `/settings/keys` at 390 px: a key's title row (an address or host name, then Unconfirmed and Expired tags) didn't wrap, nor did the key proof's three buttons. Both wrap now. `.form-actions` wraps everywhere.
- **Left:**
  - At 390 px the Shared Signals streams table widens the enterprise page by about 180 px (ssf-polish has the fix).
  - A merged first-seen finding counts 1 while its evidence has 5 signals.
  - A receiver name that fails the pattern (such as one with parentheses) is refused with no hint.

## 8. API, spec and metrics

New operations, about 30 by count:
- enterprise and org:
  - rules: list, get, create, patch, delete, test, Sigma export;
  - findings: list, get, dismiss, confirm, resolve;
  - members' credentials: list, revoke, freeze, unfreeze;
  - security settings;
  - signals: list, verify;
- the user's security endpoints (§7.1) and the appeal.
`TestEveryOperationHasMetadata` and the op count rise with them.

Spec additions:
- `x-signal: read` on operations whose reads are signals (§2.1);
- `x-agent-taint: untrusted` on operations whose responses carry untrusted text (§6).

specgen checks both, as it checks `x-audit`.

Metrics (no principal is a label):
- `hagane_signals_written_total{class}` and `hagane_signals_dropped_total{class}`;
- `hagane_findings_raised_total{rule,severity}`;
- `hagane_security_refused_total{reason}`;
- `hagane_frozen_principals`;
- `hagane_detect_lag_seconds`.

Alerts: `HaganeSignalsDropped`, `HaganeDetectLagging`.

## 9. Order of work

Each slice lands on its own. Hagane migrations are claimed with the peers at the time; the signals database has its own numbering.

1. **Clone auditing.**
   - In gitdb: `git_access` (0044), the writer, `StreamGitAccess`, `ListGitAccess`.
   - In Hagane: the signals database and writer, the git-access consumer, the `lfs.download`, `registry.pull` and `archive.download` signals, the hourly anchor and verify, and the stream classes.
   - This closes roadmap #13 and the LFS and registry gaps.
   - On main 2026-12-24 (Hagane 00139, gitdb 0044): everything here, the stream classes following the same day (00144). With it come `hagane migrate` making `hagane_signals` and the `HAGANE_SIGNALS=off` switch. Without the database, `serve` warns and records nothing, and the three operations answer 503.
2. **Refusals and sightings.** `api.refused`, `git.refused`, `credential.use`, `hagane.refusal`, sightings, and ASN/geo files.
   - Built 2026-12-24 (Hagane 00151, signals 0002): `api.refused` from the `refusals` middleware, `bearerAuth` and the rate limiter (§2.3); `security.refused.ip` in the audit log; `credential.use` and the `sightings` table (§3.1), read at `GET /user/sightings` and `GET /enterprises/{e}/sightings`; the ASN and geo files and the enterprise's settings (§3.2). `git.refused` came with slice 1. `hagane.refusal` wasn't needed (§2.3).
3. **Findings, freezing, built-in rules.**
   - The rule engine (in-line and streaming), findings, notifications, frozen state, and owners' credential management.
   - Built-ins ship in `notify` for one release on our own instance, to tune thresholds, then switch to their default modes.
   - Built 2026-12-25 (Hagane 00159):
     - The rule engine is `internal/detect`. It runs streaming only, in the detector, which reads the signals table by `recorded_at` on one replica at a time (an advisory lock) and rebuilds its counts from the last day when it takes over.
     - Nine built-ins: repo-fan-out, bulk-publicise, create-then-publicise, new-network, hosting-asn, dormant-credential, credential-after-risk, refusal-burst and token-probe. `repo.created`, `repo.exposed` and `credential.created` signals now come from the audit middleware.
     - Findings with evidence, raised once per window and added to after.
     - Notices to the scope's security readers, to the subject, or to an agent's person. High and critical findings, and appeals, are mailed link-only.
     - Frozen state on principals, credentials, SSH keys and org freezes. It holds over the API (403 `frozen`; a session may still reach its security page and appeal), git, LFS and the registry.
     - Enforce responses are freezing a credential or principal, and throttling (a tenth of the budget for the rule's window).
     - Owners list, decide, freeze, thaw and revoke members' credentials, for the enterprise and for an org. Dismissing a first_seen finding makes its value known.
     - The rules API is `GET/PATCH /enterprises/{e}/security/rules`, covering mode, thresholds and exclusions.
     - 27 operations. The new `org.security.*` and `enterprise.security.*` permissions are granted to the org and enterprise owner roles.
   - Not in this slice:
     - In-line rules at request time, which would refuse before the response: built 2026-12-29 (§4.2).
     - The workflow-*, release-tag-moved, leaked-token-push, enumeration and impossible-travel rules, whose signals aren't recorded yet. impossible-travel came with city geo (slice 7); the rest were built 2026-12-29 (00625, §4.3).
     - Findings as stream classes (OCSF 2004).
     - Unfreezing from the CLI: built 2026-12-29 (`hagane freezes`, §5.2).
4. **The pages.** Your security page, and the org and enterprise pages.
   - 4a, your page, and 4b, the org and enterprise pages and works-council mode (00174), built 2026-12-25 (§7.1, §7.2).
5. **Agents.** Taint, `agent-trust-boundary`, `agent-fan-out`, and the approval override.
   - Built 2026-12-25 (00183, §6).
6. **Custom rules.** CRUD over the API and MCP, the test runner, Sigma import and export.
   - Built 2026-12-25 (00182, §4.4). The stream classes for findings, sign-ins and refusals came with them (00181, §2.6).
   Outside agents arrive through [WAG](wag.md), whose first two slices can land before this one.
7. **Later:**
   - step-up at the IdP, with rules' `step_up` response: built 2026-12-28 (00364, [step-up-ssf-dbsc.md](step-up-ssf-dbsc.md) §1);
   - city geo and `impossible-travel` (built 2026-12-25 with the world map, signals 0004; §3.2, §4.3);
   - OpenID SSF: receiving CAEP and RISC from the IdP built 2026-12-28 (00365, step-up-ssf-dbsc.md §2); transmitting Hagane's findings, freezes and revocations built 2026-12-29 (00624, step-up-ssf-dbsc.md §2);
   - device-bound sessions (DBSC) for the SPA: built 2026-12-28, opt-in per enterprise (00366, step-up-ssf-dbsc.md §3).

## Decided

Answered 2026-12-24:
1. **Org owners see members' IP addresses** for activity in the org. That is an enterprise setting (`org_owners_see_addresses`), defaulting to on.
2. **`repo-fan-out` keeps its default of 50 repos an hour,** tuned during the notify-only release (slice 3).
3. **Signals get a separate database by default,** on the same instance or cluster as Hagane's.
