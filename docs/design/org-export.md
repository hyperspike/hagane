# Org export (roadmap #12)

Status: agreed 2026-12-27, with the answers under [Decided](#decided). E1 built ([below](#built)); the format's reference is [docs/reference/export-format.md](../reference/export-format.md).

A customer's way out is part of what it buys. DORA's exit strategies (Article 28) and every procurement questionnaire ask the same thing: can we take everything with us, in a form we can read without you? Hagane has two exports today: the audit log (paged NDJSON or CSV) and a repo's code graph. Git can be cloned. Nothing else leaves except through the API, one call at a time.

This is one archive with everything an org has: its repos and everything said about them, the way they were run, who could do what, and the record of what happened. It's written in a format of Hagane's own, documented so anyone can read it with `jq` and `tar`, and an importer reads it back into an empty Hagane. The importer is how we know nothing was left out.

## Decided

Dan, 2026-12-27:

1. **Hagane's own format**, documented. Not GitHub's migration archive, which has no place for projects, chat, findings or confidential issues. A converter can come later if a customer asks.
2. **Everything but secrets by default.** Actions logs and artifacts and registry images are opt-in, because they're the bulk. Secrets go out by name, never by value.
3. **A background job writes to object storage**, in parts, and picks up where it stopped. Org owners download through links that expire. An export is kept 7 days. Starting, downloading and deleting one are audited.
4. **Importable back into Hagane, as #12's test.** An org exported, imported into an empty Hagane and exported again comes out the same, apart from ids and times listed in the format's reference.

## What goes in

| Part | What | Default |
|---|---|---|
| The org | its settings, roles and their permissions, custom properties, IP allowlist, the IdP groups it maps | yes |
| People | members and outside collaborators: login, name, the org's verified email, role, IdP identity; teams, nested, and their members | yes |
| Repos | settings, topics, properties; a git bundle with every branch and tag; Git LFS files; deploy keys' public halves; rulesets; commit statuses | yes |
| Issues and pull requests | numbers kept, bodies, comments, edits' latest text, events, labels, milestones, assignees, reactions, cross-references; reviews, review threads and line comments, review requests; confidential ones too, marked | yes |
| Releases | notes, tags, assets | yes |
| Attachments | every file a comment, issue or message links | yes |
| Projects | fields, items and their values, views and their order, workflows, links to repos | yes |
| Chat | the org's channels and threads, messages, reactions, attachments; who was in each. **Not** direct conversations: those go out only through the enterprise's legal-hold export ([chat](chat.md)) | yes |
| Security | the org's findings and their states, and freezes. Rule settings and baselines are the enterprise's, not the org's, and stay out | yes |
| Actions | workflows' settings, schedules, variables, environments and their reviewers and rules, runners' names and labels; secrets' names and when they changed | yes |
| Webhooks | their URLs, events and settings, without their secrets; not their deliveries | yes |
| The audit log | every record of the org's, with the hash chain's start and the anchors that cover it, so the copy can be checked without Hagane | yes |
| Actions runs | runs, jobs and their logs | opt-in |
| Actions artifacts | the files runs kept | opt-in |
| Packages | the registry's images: manifests, tags, layers | opt-in |

Left out on purpose: secrets' values, tokens, credentials and their hashes, sessions, notifications and watch settings (each person's own), search indexes and code graphs (rebuilt from the code), caches, webhook deliveries.

## The format

A set of tar files, `<org>-<yyyymmddThhmmssZ>-0001.tar` and on, each downloaded on its own. A part ends after the unit (the org, or a repo) that takes it past 4 GiB, so a part is about that size, or one very large repo. Inside, one tree:

```
manifest.json                  format, version, org, when, what Hagane, what was asked for, and every file's size and SHA-256
org.json  roles.jsonl  members.jsonl  teams.jsonl  properties.jsonl
repos/<name>/repo.json  git.bundle  labels.jsonl  milestones.jsonl
             issues.jsonl  comments.jsonl  events.jsonl  reactions.jsonl
             pulls.jsonl  reviews.jsonl  review_comments.jsonl
             releases.jsonl  lfs.jsonl  rulesets.jsonl  statuses.jsonl  actions.jsonl
projects/<number>/project.json  items.jsonl  views.jsonl
chat/conversations.jsonl  chat/<conversation>/messages.jsonl
security/findings.jsonl  ...
audit/records.jsonl  audit/chain.json
blobs/sha256/<hex>             each file once, whoever links it
```

- **JSON Lines**, one record a line, in a stable order (by number, then creation), so two exports of the same org can be compared with `diff`.
- **People** are referred to by login in every record, and described once in `members.jsonl`. Someone who left keeps their login and is marked as gone. A deleted account is `ghost`, as on GitHub.
- **Files** are referred to by SHA-256: an attachment, a release asset, an LFS file or an avatar is in `blobs/` once. LFS files are shared across an enterprise's orgs, so an export includes only those its repos' histories name.
- **The manifest** comes last, in the last tar, and lists every other file's size and hash. Each part's own size and hash are in `getOrgExport` and in a download's `Digest` header, so a damaged part shows before it's unpacked.
- **Versioned:** `"format": "hagane-export", "version": 1`. A field added is a minor change readers ignore. A field changed or removed is a new version, and the importer reads every version still in support.
- **The reference** is `docs/reference/export-format.md`, a section per file with each field's meaning. The test that writes an archive checks that every field it wrote is described there.

## How it runs

- **Starting one:** `POST /orgs/{org}/exports` with what to include. The new permission `org.export` is the owners' by default. Agents may not (`x-agent: deny`). One export runs per org at a time.
- **A worker**, like the import worker: it takes an export under a lease, renews it while it writes, and writes part after part to the blob store, under `exports/<enterprise>/<export>/`. A part is gathered in `HAGANE_EXPORT_DIR` first, since a tar entry's size comes before its bytes. Each finished part is recorded, so a restarted worker carries on from the next one. A repo's bundle comes from gitdb's `GetBundle`.
- **A consistent picture:** each table is read in one repeatable-read transaction per repo, and the audit log up to a sequence fixed at the start. Something written while the export runs either is in it or isn't, never half of it. The manifest says the audit sequence and each repo's gitdb generation it reached.
- **Status:** `GET /orgs/{org}/exports` and `/exports/{id}`: state, parts done, bytes, counts by kind, and the error if it failed.
- **Downloads:** `GET /orgs/{org}/exports/{id}/parts/{n}` streams the part from storage, with its `Digest`. Each download is audited (`org.export.downloaded`), so the record shows who took the data out.
- **Kept 7 days**, then housekeeping deletes the parts. An owner can delete one sooner. A legal hold on the org doesn't keep exports, since they're copies.
- **The SPA:** Org settings → Export: start one, pick the opt-ins, watch it, download the parts.
- **Metrics:** `hagane_exports_total{result}` and `hagane_export_bytes_total`.

## The importer

A Hagane export is brought into an **empty org**, one with no repositories, as its own job, not as a fifth forge in `internal/importer`: that pipeline calls a forge's API repo by repo, and an export is a whole org on disk.

- **Two ways in:** `createOrgExportImport` with `from_export`, a finished export of this enterprise's that the caller may also export, whose parts are already in storage; or with `parts`, then `uploadOrgExportImportPart` for each tar. Before anything is written, every part's size and hash and every file's hash are checked against the manifest.
- **People:** an export this Hagane wrote for the same enterprise has the same people, matched by login. Any other is matched only by sign-in, the IdP's provider and subject; the rest become import identities of the manifest's `host`, as another forge's people do, or no one where a record has no place for one. An uploaded export never matches by login, whatever its manifest says: its people would be whoever its maker named. Releases, assets and attachments must have an author: the requester stands in, counted.
- **Git:** gitdb's `ImportBundle` takes the bundle as a stream and commits its refs at once, into a repo being imported, as `ImportFetch` does; the secret scan runs on it, and the import waits for the scan.
- **Everything else** in the order it was written, ids mapped as they're made, so references, `/attachments/<id>` links in text, replies, project items and threads point at the new records. Links to another org's issues are kept for an export of this enterprise, never to a confidential one.
- **What doesn't come over** is listed on the import, `left_out`, by kind with why: secrets' values, runners (they register again), deploy keys (gitdb registers them), schedules (rebuilt on the next push), agent tasks, freezes, and the opt-ins. Webhooks come over inactive, without their secrets.
- **The audit log** comes over as evidence, records and chain, beside the new org's log and never in it.

**The round-trip test** exports the demo org, brings it into an empty org of the same Hagane, exports that, and compares the two file by file, with ids numbered by first appearance and the org's login replaced. What can't round-trip (above) is left out of the comparison, and each such file is named in the test with why. It runs on the fake gitdb; `TestOrgExportImportOnGitdb` runs the bundle through a real one under Hagane's authorization provider.

## Slices

| Slice | What | Migration |
|---|---|---|
| **E1** | The export job, the format, the parts and downloads, `org.export` with its audit events; the org, people, repos with bundles and LFS, issues and pull requests and all their parts, releases, attachments; the reference for those | 00232 |
| | Moved from E1 to E2 when E1 was built: rulesets, commit statuses, deploy keys, avatars, and fixing the audit sequence | |
| **E2** | Projects, chat channels, security, Actions settings, environments, webhooks, rulesets, the audit log with its chain and `hagane audit verify <dir>`, which recomputes it and checks it against the anchors; the opt-ins (runs and logs, artifacts, packages); the SPA screen | 00233 |
| **E3** | The importer, gitdb's `ImportBundle`, the round-trip test | 00241, and gitdb's next |
| **E4** | Chat's other half: the enterprise's export of direct conversations for a legal hold, with a reason and audited ([chat](chat.md) CH6), in the same format | 00242 |
| **E5** | The everyday tables ([everyday](everyday.md) D4–D11) out and back in: org labels, cadences, autolinks, pins, edit history, forwards, time, download counts, mirrors, the wiki | 00277 (renumbered at landing) |

E1 is useful by itself: code and everything said about it, which is most of a customer's way out.

## Built

**E1**, 2026-12-27 (00232; 5 operations):

- **The job:** `org_exports`, with its parts and the blobs each holds. Its units (the org, then each repo) are fixed when it starts, and a part is recorded once it's in storage. So a worker that stops is followed by one that carries on with the next unit, and writes each file once. A failure is tried again 6 times, a minute, 4, 9… after; a wrong size or hash is not.
- **The readers:** one worker-only SQL function per kind of record, `hagane_export_*`, giving records already in the format's shape. `internal/export` adds the files. Each unit is read in one repeatable-read transaction.
- **Files:** release assets and Git LFS files are checked against the SHA-256 Hagane recorded. Attachments, which have none, are hashed as they're copied. A file storage doesn't have is listed in the manifest's `missing` and doesn't fail the export.
- **The API:** `listOrgExports`, `createOrgExport`, `getOrgExport`, `deleteOrgExport` and `downloadOrgExportPart`, under `org.export` (owners, and the `org:export` scope), agents refused. Creating, deleting and each download are audited. Exports need the blob store: `503 not_configured` without one.
- **Kept 7 days:** the worker deletes the parts of exports expired, deleted or failed.
- **The reference** describes every file and field. `TestOrgExport` fails on a field it doesn't describe, and `TestOrgExportParts` stops an export partway and checks that it carries on without writing a part twice.

**E2**, 2026-12-27 (00233; no operations):

- **More units:** after the repos come `projects`, `chat`, `security` and `audit`, so an export has 4 more units than repos plus one. The audit sequence is fixed with the units: the log is exported up to the enterprise's last record when the export began, so it holds what the rest saw.
- **The org and each repo:** secrets by name, variables, webhooks without their secrets (`has_secret`), rulesets, runners by name and labels. The org's avatar. Each repo's environments with their reviewers, variables and secrets' names; deploy keys' public halves; commit statuses and check runs; workflows' settings and schedules; who may run without approval; agent tasks.
- **Projects** with fields, items, values, views and workflows. A project's item from another org's repository is left out, not named.
- **Chat:** channels and threads with members, messages with edits and reactions, and their attachments. Direct conversations are not in it (E4).
- **The audit log:** each of the org's records carries its canonical text, `prev_hash` and `hash`. `audit/chain.json` holds Hagane's check of the enterprise's whole chain at export time, its restarts, and the anchors. `hagane audit verify <dir>` recomputes every hash, compares each record with its text, checks links between consecutive records and the anchors that fall on the org's records, and says plainly that the links through other orgs' records rest on Hagane's check. A changed event, text or hash fails it (`TestOrgExport`).
- **The opt-ins:** runs with jobs, tries and each try's log as a file; artifacts not yet expired, their blocks joined into one file; packages' manifests and tags, and each manifest's and layer's bytes, fetched from the storage registry with a pull token (`Server.PackageContent`). Without a registry, or for bytes it doesn't have, they go in `missing`. Tested with a run, a two-block artifact and an image the registry lacks; fetching from a real registry is untested.
- **The SPA:** Org settings › Export, for owners: start one with the opt-ins, watch it, download its parts with their hashes, delete it.

**E3**, 2026-12-27 (00241; 4 operations; gitdb's `ImportBundle`):

- **The job:** `org_imports`, with its parts, people, id maps, repos and links pending until every repo is in. Its units are people, the org, each repo, projects, chat, security, audit and the end; each is one transaction, so a worker that stops is followed by one that carries on. A repo's history is loaded before its unit's transaction, and loading it again changes nothing.
- **The writers:** one worker-only SQL function per kind of record, `hagane_org_import_*`, each the inverse of its reader.
- **The API:** `listOrgExportImports`, `createOrgExportImport`, `getOrgExportImport` and `uploadOrgExportImportPart`, under `org.export`, agents refused, creating and each upload audited. It needs the blob store and a gitdb that takes bundles: `503` without them.
- **Found on the way:** E2 exported no repo's own webhooks, rulesets or runners, whose rows have no org; 00241 fixes their readers.
- **Tests:** the round trip; an upload in parts, with a part sent again, one past the last, and an export whose manifest claims the enterprise matching nobody by login; an export brought in by someone who can't export its org, refused; the real gitdb.
- **The SPA:** Org settings › Export › Bring in an export, while the org has no repositories: pick a finished export of another org here, or upload its tar files, put in order by their names; then watch it, with who its people became and what wasn't brought in, and why.
- **From where it is (00264):** an import also takes an export where it is, so nobody downloads its parts to upload them again. `from_hagane` names another Hagane, the org there, its export and a token there that may read the org's exports: this Hagane lists the parts through that one's API when asked, so a refused token or a wrong id is said at once, and the worker fetches each through the download API, checking its hash, so every download is in that Hagane's audit log. `from_bucket` names the export's own folder in the bucket its parts are in (`s3://bucket/prefix/exports/<enterprise>/<export>`), with an access key for it, for a cut-over when the old Hagane is down: the parts are found by their names, 1 to n with none missing. This Hagane's own storage credentials are never used for a bucket someone names. Both go through the egress client the forge importers use, so a private address needs `HAGANE_IMPORT_ALLOW`, and https unless in tests. The token or secret key is sealed (AAD `org_import_sources.secret:<import>`), and a trigger forgets it, with the access key, when the import ends, however it ends; the audit record says where from, never the credential. Fetched parts are stored as uploaded ones, so a retry fetches only those missing. People are never matched by login: the export isn't this Hagane's, whatever its manifest says.

**E4**, 2026-12-27 (00242; 5 operations):

- **An export's kind:** `org_exports` gains `kind` (`org` or `direct`), the hold, the reason and the custodians, and the same worker writes it, with `hold.json` and `chat/`, kept 7 days and swept as any export is.
- **What a hold keeps:** a user hold's export has its user's direct conversations; an enterprise hold's names whose, 1 to 100 logins; an org or repo hold keeps no direct conversation, so it is refused. Every direct conversation a custodian is or was in, with deleted messages and who deleted them, every edit, those who left, and unlinked files.
- **The API:** `listHoldExports`, `createHoldExport`, `getHoldExport`, `deleteHoldExport` and `downloadHoldExportPart` under the enterprise's holds. Asking, deleting and downloading need `enterprise.holds.write`; each is audited, the request with its reason. No org lists one, and no org imports one.
- **The SPA:** under each user or enterprise hold in Enterprise settings › Retention and legal holds: ask for one with a reason (and whose, for an enterprise hold), watch it, download its parts with their hashes, delete it.
- **Found while building the SPA:** the export lists left out a finished export's parts, so the Export page (E2) offered nothing to download; both lists now carry them.

**E5**, 2026-12-27 (00277; no operations):

- **The org's files:** `labels.jsonl` (org labels; a repo's copy of one is its label with `org_label`), `cadences.jsonl`, `autolinks.jsonl`, written before any repo is made on import, so each new repo takes the org's labels; the repo's own copies then take the place of those the trigger made, as they were, and a repo's own label of an org label's name stays its own.
- **Files hidden from agents** ([agent-hidden-files](agent-hidden-files.md)): `agent_hidden_paths.jsonl` for the org and for each repo, with the other settings.
- **A repo's:** `edits.jsonl` (issues' and comments' edit history, deleted versions without their text), `pins.jsonl`, `forwards.jsonl`, `estimates.jsonl`, `time_entries.jsonl` (in the order recorded, which the import keeps), `autolinks.jsonl`, `mirrors.jsonl` without their secret, and `wiki.bundle` beside `git.bundle`; `repo.json` gains `wiki_enabled`, a release its `downloads` by day.
- **Cadences:** a cadence gets a new id, and since its iterations' ids derive from it (`md5('cadence:'||id||':'||n)`), each old iteration id is recorded as its new one, as a project's options are, so a following field's iterations, items' values, views and workflows all name the new ones.
- **The wiki:** made in gitdb as a repo being imported, `<name>.wiki` under the key `wiki-<repo id>`, so ImportBundle takes it; `hagane_gitdb_importing` counts a wiki as its repo's, and it opens when the repo does, in the end.
- **Forwards** wait for every repo, and are kept where a link would be (`hagane_org_import_target`); the rest are counted in `left_out` as `forwards`.
- **Left out, with why:** mirrors come in off and without their credential (`mirrors`, those that were on or had one); a Slack webhook's URL is its secret, so it isn't exported (`slack_webhooks`). Saved replies, follows, release notifications and watching for releases are a person's, and aren't in an export; nor are people's links to their Slack accounts, or Slack sign-ins under way. An org's Slack workspace and Jira connection (D12) aren't exported either, each bound to the other service's credentials, and a Slack workspace to one org: the manifest's new `left_out` counts them, with why, and an import adds that to its own.
- **Found on the way:** the end of an import rewrote attachments' links in bodies, which the edit history trigger (00247) would have kept as edits; it no longer does during the rewrite, and edits' own text is rewritten too.
- **Left:** D14's translations, not yet committed.
