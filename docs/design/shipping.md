# Shipping: licence, licence keys, trademark, support bundle, air-gapped install (design, 2026-12-27)

Roadmap #16: what Hagane needs before it can be shipped to anyone at all. Dan decided the licence and the licence keys' rules on 2026-12-27. The rest are proposals, built in the slices at the end.

> **Superseded in part, 2026-12-30 (Dan):** Hagane and gitdb are open source, under the Apache License 2.0. `LICENSE` is the Apache-2.0 text, and `NOTICE` names Hyperspike and the parts under their own licences. Licence keys stay in the code, but enforcement is **off by default**, behind `HAGANE_LICENCE_ENFORCE=1` (see §3, decision 15). Hyperspike's paid offering is a hosted SaaS, not licence keys for self-hosted installs. §1 and decision 8 below are kept as the record of what was decided before.

## 1. Hagane's licence

**Now (2026-12-30):** Apache-2.0, for Hagane and for gitdb's server. The table of parts under their own licences still applies, and is in `NOTICE`; the third-party notices below still ship, as Apache-2.0 requires of a binary that links MIT, BSD and Apache-2.0 code.

**Decided on 2026-12-27, superseded:** Hagane is proprietary for now. Relicensing it under Apache-2.0 is to be reconsidered later. gitdb's server is proprietary too, from now.

- `LICENSE` at the root: "Copyright Hyperspike. All rights reserved", and that use needs a written agreement with Hyperspike. The terms themselves are the agreement's, not the file's.
- **What keeps its own licence**, with its notice kept beside it:

  | Path | Licence | Why |
  |---|---|---|
  | `internal/codeboard/` | Apache-2.0 (Voucher Security), `LICENSE` and `NOTICE` | absorbed from Codeboard. Apache-2.0 allows it inside a proprietary work as long as the licence and notice ship with it |
  | `internal/actions/LICENSE.gitea` | MIT (Gitea, Gogs) | the parts of the runner protocol taken from Gitea |
  | `proto/LICENSE.actions-proto` | MIT | the runner protocol's protobufs |
  | `third_party/actionlint` | MIT | vendored |
  | gitdb's `api` module | Apache-2.0, as gitdb decided on 2026-12-21 | its public API and clients; only the server becomes proprietary |

- **Third-party notices.** A proprietary binary that links MIT, BSD, Apache-2.0 and MPL-2.0 code must ship their licence texts and notices.
  - `make notices` writes `THIRD_PARTY_NOTICES.txt` from every Go module the binaries link (`go list -deps`) and every npm package in the SPA's production bundle. It takes each one's licence file from the module cache or `node_modules`.
  - Each dependency is recorded with its licence in `docs/licences.csv`, as gitdb's audit does. A new dependency, or a changed licence, fails `make check-notices` (and CI) until someone reviews it and runs `UPDATE=1 make notices`.
  - **Refused outright:** GPL, LGPL, AGPL, SSPL, BUSL and any licence the classifier doesn't know, unless an allow-list row says why.
  - The notices are embedded in the binary. `hagane notices` prints them, `/licences.txt` serves them, and the image carries them in `/usr/share/doc/hagane/`.
  - The reviewer agent's binary, which ships in its own image, has its own: `docs/licences-reviewer.csv` and `cmd/hagane-reviewer/THIRD_PARTY_NOTICES.txt` (`hagane-reviewer notices`, `/usr/share/doc/hagane-reviewer/`), from the same `make notices` and `check-notices`.

## 2. Trademark

The "knockout" search is done; a clearance search isn't (§6, K0).

- **Searched (2026-12-27), on the web only:** no registered software mark named HAGANE was found.
- **Uses of the name found:**
  - **Hagane Software**, a web and mobile app developer in Monterrey, Mexico, since 2014 (App Store, Google Play, Crunchbase). It's the nearest, in classes 9 and 42.
  - **Hagane: The Final Conflict**, a 1994 Super Famicom game by Hudson Soft (now Konami's), class 9 for games.
  - **HAGANE**, a Japanese heavy metal band (class 41).
  - **Yasuki Hagane**, a registered steel mark of Proterial (class 6).
- **Not searched:** the registers themselves. USPTO Trademark Search, EUIPO's TMview, WIPO's Global Brand Database and Japan's J-PlatPat all refuse scripted queries.
  - "Hagane" (鋼) is a Japanese word, so J-PlatPat matters most.
  - A word meaning "steel" is arbitrary for software, which helps registration.
- **Next:** a clearance search by counsel in classes 9 and 42 (and 35 for SaaS), in the US, EU, UK and Japan, and the domains Hyperspike would use. Then file.

## 3. Licence keys

### Decided (Dan, 2026-12-27)

1. A self-hosted cell needs a **signed licence file**, checked **offline**: no phone-home, ever.
2. **No licence installed:** a 30-day trial from the cell's first migration. Then it's treated as expired: read-only.
3. **Expiry:**
   - banners to enterprise owners from 30 days before;
   - 30 days' grace after, with warnings and everything still working;
   - then the cell turns **read-only** until a new licence is installed.
4. **Seats:** a seat is an active person, a `principals` row of kind `user` that isn't deleted (SCIM deactivation soft-deletes). Bots and agents never take a seat. At the licence's count, **new people are refused**: a SCIM create or reactivation, or a first sign-in. Nothing else stops.
5. Even when read-only, these always work:
   - reads, clones and downloads;
   - sign-in, sign-out and revocation;
   - org export;
   - installing a licence.

   Data is never held back.

### Proposed

6. **The file.** Text, so it can be pasted, mailed or kept in a Secret:

   ```
   -----BEGIN HAGANE LICENCE-----
   <base64url of the payload JSON>.<base64url of the Ed25519 signature>
   -----END HAGANE LICENCE-----
   ```

   The payload:
   - `v` 1, `id` (a UUID) and `key` (the signing key's id);
   - `customer` (a name, shown to owners);
   - `issued`, `starts` and `expires` (RFC 3339, all required, so nothing is perpetual);
   - `seats` (≥ 1);
   - `notes` (free text, shown).

   The payload is signed as the exact bytes in the file, so its JSON is never re-encoded before checking.
7. **Keys.** The public keys are compiled into the binary as a keyring by id, so a key can be retired and a new one added in a release.
   - The private key never enters the repo. `cmd/hagane-licence` (`keygen`, `sign`, `verify`; not shipped) signs with a key from a file.
   - Tests sign with a keyring of their own, passed to `licence.Verify`. No build flag or environment variable makes a binary accept any other key.
8. **No development bypass.** The demo and the tests start from a new database each time, so each is within its trial. The cell's first migration is stored as `licence_state.trial_started`; a cell that already exists when 00239 runs starts its trial then. There's no flag that skips the check, because a flag would be one for every customer too.
9. **Installing:**
   - `hagane licence install <file|->` and `HAGANE_LICENCE_FILE`, which every process reads at start and every hour, so a Secret can be rotated in place.
   - Both verify the file, then write the singleton `licence` row: the raw text, the payload's fields as columns, who installed it and when. A trigger sends `NOTIFY hagane_licence`.
   - Installing writes even in read-only, as the schema owner, since it's the way out.
   - A licence that is older (by `issued`) than the one installed is refused unless `--force` is passed, so a stale Secret can't replace a renewal.
   - `hagane licence status` prints the state, seats used and expiry, and `--json` gives the same.
10. **Every process re-verifies.** At start and hourly, each process verifies the row's raw text and its columns against the payload.
    - A row whose columns don't match its signature (edited by hand) counts as no licence: the trial if one is left, else expired.
    - This isn't meant to stop someone who controls the database and the binary. It's meant to keep an honest cell honest, and the agreement covers the rest.
11. **The clock.** Each process raises `licence_state.seen_until` to its own `now()` every hour. Expiry is judged against the later of `now()` and `seen_until`, so turning a clock back doesn't undo an expiry already seen.
12. **Seats are enforced in the database.** A trigger on `principals`, `BEFORE INSERT OR UPDATE OF deleted_at`, fires for a `user` that is becoming active.
    - It takes an advisory transaction lock, so two provisionings race to one answer, then counts active users. At the licence's `seats` it raises SQLSTATE `HG402`.
    - Every path is covered, including ones added later: SCIM create, replace and activate, first sign-in through OIDC or SAML (`hagane_login`), the CLI's `enterprise-owner`, and restore's replay.
    - The server maps `HG402`:
      - SCIM: 403 with a SCIM error whose detail is "the licence's N seats are taken", which Okta and Entra show to the IdP admin;
      - sign-in: a page saying so;
      - the CLI: an error.
    - In the trial, and in grace after expiry, the count is the last licence's, or unlimited when there's never been one.
13. **States**, from the row and the clock:

    | State | When | Effect |
    |---|---|---|
    | `trial` | no licence, within 30 days of `trial_started` | banner to enterprise owners, counting down |
    | `valid` | between `starts` and `expires − 30 days` | none |
    | `expiring` | within 30 days of `expires` | banner to enterprise owners |
    | `grace` | within 30 days after `expires` | banner to everyone signed in, and an alert |
    | `expired` | past grace, or past the trial | read-only (decision 14) |
    | `not_yet` | before `starts` | treated as no licence |

14. **Read-only comes from maintenance mode** ([maintenance and upgrades](maintenance-and-upgrades.md), M1), agreed with the maintenance session on 2026-12-27.
    - The licence is a source of its own: `w.AddSource(maintenance.FromLicence, …)`, polled with the others.
    - With `KeepDatabase`, pooled connections stay writable, so sign-in and export can write.
    - Operations marked `x-maintenance: licence` (org export's) still run while the licence is the only refusing source. Sign-in, sign-out and revocation are allowed then too.
    - Workers pause as in read-only, except backup cuts, clone auditing, audit streams and org export's.
    - `/meta` and `Hagane-Maintenance` say read-only, with source `licence` and the reason ("The licence expired on 2027-03-01. Install a new one with `hagane licence install`").
15. **Visible to whoever needs it:**
    - `getLicence` (`GET /enterprise/licence`) gives the state, customer, seats used and total, the expiry and the days left. It's readable by enterprise owners (`enterprise.licence.read`).
    - The SPA shows the banners in decision 13 and a licence section in enterprise settings.
    - Metrics: `hagane_licence_expires_timestamp_seconds`, `hagane_licence_seats` and `hagane_licence_seats_used`, plus alerts at 30 and 7 days before expiry and at 90% of seats.
    - Audit: `licence.installed` and `licence.read_only_started`/`ended` go into every enterprise's chain, as system events (actor `hagane`). A refused seat is audited as `licence.seat.refused` in the enterprise it was refused in.
16. **One licence per cell.** A cell may hold several enterprises; the seats are counted across them. A licence isn't bound to a cell's id: binding would mean a customer sending an id before every renewal, for little gain.

### Not doing

- **Features or editions in the licence.** Nothing is gated by edition yet. The payload's `v` leaves room.
- **Usage metering in the licence.** The enterprise research's metering (CI minutes, agent runs, tokens) is its own item.
- **SaaS.** A hosted cell is licensed by contract and doesn't need a file.

## 4. Support bundle

`hagane support bundle [-o file|-] [--since 24h] [--logs DIR|-] [--names]` writes a `.tar.gz` for a support engineer.

- **It sends nothing anywhere.** The customer reads it and decides what to share.
- It runs with the same environment as `serve`. On Kubernetes, `kubectl exec deploy/hagane -- hagane support bundle -o - > bundle.tgz`.
- It only reads.

| File | What |
|---|---|
| `MANIFEST.txt` | every file, its size and what it holds; what was redacted, and how |
| `version.json` | release, commit, Go version, OS and architecture, the newest migration each binary knows; with M1, `processes` (every replica's version) |
| `config.txt` | every `HAGANE_*` variable set: names always, values only where they can't be secret (decision 17) |
| `databases.json` | for each of the four databases: reachable, server version, migrations applied and pending, size, the 20 largest tables, connections by state, transactions open more than 60 s (age and state, not their SQL), standby lag, extensions |
| `work.json` | backlogs: jobs queued and running, webhook deliveries pending and failing, imports and exports, the search index's lag, graph builds, the registry's collection, leader locks held |
| `services.json` | Valkey (version, memory, persistence), the blob store, gitdb (health, version), the registry door, OpenBao, SMTP, IdP discovery: each reachable or not, with the error |
| `licence.json` | the state, customer, seats used and total, and the expiry |
| `backup.json` | `hagane backup status`, the restore gate, maintenance's state |
| `metrics.txt` | a scrape of `HAGANE_METRICS_LISTEN`, if it's set |
| `logs/` | only with `--logs`: the files or stdin, redacted (decision 18), from `--since` |

17. **Config values.** A value is shown only for variables known to be safe: durations, numbers, on/off, enum settings and listen addresses. A URL is shown with its userinfo, query and fragment removed. Anything else, including every name with `KEY`, `TOKEN`, `SECRET`, `PASSWORD` or `DSN`, says only `set`.
18. **Redaction.** Every text file passes through one redactor. It removes:
    - Hagane's tokens (`hagane_pat_`, OAuth and session prefixes), JWTs, `Bearer` values, AWS keys, PEM blocks and passwords in URLs;
    - without `--names`, the names of repos, orgs and people that the bundle's own queries would show (counts are kept).

    The manifest lists how many of each kind it removed.
19. **No content.** No issue, comment, file, commit message or audit entry goes into a bundle.

## 5. Air-gapped install

No phone-home is already a rule. These are the outbound connections Hagane makes, and how each is pointed inward or turned off:

| Outbound | Default | Air-gapped |
|---|---|---|
| Dependency fetching for the graphs (Go proxy, sumdb, crates.io, npm, PyPI, Maven Central, NuGet) | public registries, only for repos that turn fetching on | `HAGANE_GRAPH_REFERENCE_REGISTRIES` to mirrors, or `HAGANE_GRAPH_REFERENCE_FETCH=off` |
| OSV advisories | daily from Google's bucket | `HAGANE_GRAPH_ADVISORIES_URL` to a mirror, or off and imported from files (decision 21) |
| Actions' `uses:` host | `https://github.com`, hard-coded | `HAGANE_ACTIONS_DEFAULT_URL` (new), for example the forge itself, with the actions mirrored into it |
| Importers | github.com and gitlab.com offered, any host typed in | the hosts the customer has |
| IdP, SMTP, webhooks, audit streams, Ollama, WAG issuers | what's configured | what's configured |

20. **`HAGANE_AIRGAPPED=1`** turns every public default off at once:
    - fetching and advisories, unless their mirror variables are set;
    - Actions' default host becomes `HAGANE_BASE_URL`;
    - importers offer no public host.

    `serve` logs every outbound host it is configured to reach, once, at start.
21. **Advisories from files.** `hagane graph advisories fetch --out DIR` runs on a connected machine and downloads OSV's six ecosystem archives. `hagane graph advisories import DIR` loads them on the inside, through the same `reference.ImportAdvisories` the daily import uses.
22. **`hagane airgap check`** lists the outbound hosts the configuration names. With `--probe` it also tries a public address, and says whether it could reach it: a cell meant to be air-gapped that can reach the internet is a finding.
23. **Images.**
    - `deploy/airgap/images.txt` lists every image a cell runs: Hagane, gitdb, the graph Postgres, Valkey, the registry, the runner, at pinned digests.
    - `make airgap-bundle` saves them, with the OSV archives and the notices, into one OCI-layout tarball, plus a checksum file.
    - The guide shows loading them into the customer's registry, which can be another Hagane's.
    - The Kubernetes install itself waits for the forge-operator driver (#3). Until then, the air-gapped guide covers the compose layout.
24. **Licence keys work offline already** (§3). Time comes from the customer's NTP.

## Slices

| Slice | What | Migrations |
|---|---|---|
| K0 | `LICENSE` in Hagane and gitdb's server; third-party notices, `docs/licences.csv`, `make notices` and `check-notices`, `/licences.txt`, `hagane notices`; this design and the trademark knockout | none |
| K1 | Licence keys: `internal/licence`, `cmd/hagane-licence`, the row, trial and clock (00239), `hagane licence install|status`, `HAGANE_LICENCE_FILE`, the seat trigger and its mapping, `getLicence`, banners, metrics, alerts, audit | 00239 |
| K2 | Read-only on expiry through M1's `AddSource`, once M1 lands | 00240 if needed |
| K3 | `hagane support bundle` | none |
| K4 | Air-gapped: `HAGANE_AIRGAPPED`, `HAGANE_ACTIONS_DEFAULT_URL`, advisories from files, `airgap check`, the image list and bundle, the guide | none |

## As built (enforcement off by default, 00870)

- Decision 15 (Dan, 2026-12-30): enforcement is off unless `HAGANE_LICENCE_ENFORCE=1`. This replaces decision 8 ("no development bypass"): the flag is the switch for every install, and it is off by default.
- `licence_state.enforced` holds it for the cell. Every `hagane serve` process sets it from its environment on start and hourly (`hagane_licence_enforce`), so the seat trigger, which runs on every path, sees it too.
- Off, the state is `off`: no trial, no seat limit, never read-only, no banner, no alert. An installed licence is reported, but it limits nothing.
- Turning it on starts the trial then (`trial_started` is set to the later of now and the latest time seen), not at the first migration. Turning it off and on again restarts the trial. That's acceptable, because whoever sets the flag can leave it off.

## As built (K1, 00239)

- `internal/licence` parses, verifies and judges; `Install` and `Load` read and write the row. `cmd/hagane-licence` makes keys and signs.
- **Hyperspike's first key** is `hs-2026-1`. Its private half was made on 2026-12-27, kept outside the repo (mode 0600). It should move to offline storage or OpenBao. If it's lost or exposed, a new key goes into `licence.Keys` in a release and the old one comes out; licences it signed then need reissuing.
- The seat trigger is `principals_licence_seats`. It reads `licence.seats` as written. Hagane re-verifies the row hourly, and a row whose seats don't match its signature makes the licence count as none.
- Read-only on expiry (K2) isn't wired yet: `Status.ReadOnly` is computed and shown, and the maintenance session's `AddSource(maintenance.FromLicence, …)` takes it once M1 lands.
- The SPA has a banner across every page for owners when the licence isn't plainly valid, and Enterprise settings › Licence. Neither has been tried in a browser.
- The operators' guide is [guides/licence.md](../guides/licence.md).

## As built (K3)

- `internal/support` holds the redactor, the settings filter and the bundle writer. `hagane support bundle` collects the rest ([guide](../guides/support-bundle.md)).
- Names are hidden by token. Each word in the text is looked up among the cell's logins, org names and repo names, at least four characters long. A name can still show where it's joined into a longer word.
- `services.json` dials the host of every `HAGANE_*_URL` and `_ADDR`. It doesn't speak their protocols, so "reachable" means the port answers, not that the service works.
- Tried by hand against a migrated scratch database; unit tests cover the redactor, the settings and the archive.

## As built (K4)

- `HAGANE_AIRGAPPED=1` and `HAGANE_ACTIONS_DEFAULT_URL` are done ([guide](../guides/air-gapped.md)).
- A Go mirror without `HAGANE_GRAPH_REFERENCE_GOSUMDB` is refused at start rather than quietly unverified.
- `hagane graph advisories fetch|import`, `hagane airgap check [--probe]`, `deploy/airgap/images.txt` and `make airgap-bundle` are built.
- Importers still offer github.com and gitlab.com in the SPA; a person can type an inside host instead.
- `make airgap-bundle` hasn't been run end to end: it builds both images and downloads every OSV archive. Its parts have run separately: the image list parse, and the advisory import, which is `reference.ImportAdvisories`, as the daily import uses.
