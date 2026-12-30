# Audit log as Iceberg tables, and crypto-shredding a person's audit trail

Status: proposed 2026-12-28, on main a89c9856 (migrations 00520–00521). Every choice is listed under [Decisions taken](#decisions-taken) for Dan to review.

Two roadmap rows from Enterprise and identity:

- **Audit log as Iceberg tables.** A customer's warehouse or SIEM (Snowflake, Athena, Spark, Trino, DuckDB) pulls the audit log from its own bucket, instead of Hagane pushing it ([siem-export.md](../research/siem-export.md), mode A).
- **Crypto-shred of a person's audit trail.** A GDPR erasure request reaches the audit log. The records stay, and stay verifiable, but the person's data in them can't be read any more, in Hagane or in any copy of it.

They are one design because the second changes what the first writes. An Iceberg file in a customer's bucket is one more copy that a shred must reach.

## Part 1: crypto-shred

### What counts as personal

An audit record names up to three people:

| Role | Columns | Whose |
|---|---|---|
| actor | `actor_login`, `source_ip`, `user_agent` | the principal who acted (`actor_id`) |
| on behalf | `on_behalf_login` | the human an agent or bot acted for (`on_behalf_of`) |
| approver | `approved_by_login` | the person who approved (`approved_by`) |

Ids (`actor_id`, `on_behalf_of`, `approved_by`, `credential_id`) are pseudonymous and stay. They are what joins a record to a person without naming them. `detail` is not covered: it is the event's own data, and the restore's replay reads it. Writers keep logins, emails and addresses out of `detail`. The events that still put a login there are listed under [Not done](#not-done).

A shred works per person, not per record. Shredding the actor of a record that someone else approved leaves the approver's login readable.

### Keys

Each person has a data key in each enterprise. It is 32 random bytes in `audit_subject_keys`, wrapped by the sealing main already uses: `secrets.Sealer`, which is OpenBao Transit in production and the key file in development. The associated data binds each wrapped key to its row. Envelopes are AES-256-GCM, one per record and role, in `audit_pii`. Each envelope's associated data names the enterprise, the record's seq, the role and the key. So an envelope copied to another record doesn't open.

When a record's actor has no principal, for example a failed sign-in under a name nobody has, the database looks the login up in the enterprise. If there is still no principal, the record's personal data goes under the enterprise's *unattributed* key (subject `00000000-…`). That key can't be shredded per person; retention removes those records.

The keys are reached through one small interface, `auditlog.KeyWrapper`:

```go
type KeyWrapper interface {
    Wrap(ctx context.Context, enterprise uuid.UUID, dek []byte, aad string) (string, error)
    Unwrap(ctx context.Context, enterprise uuid.UUID, wrapped, aad string) ([]byte, error)
    Name() string
}
```

`auditlog.SealerWrapper(secrets.Sealer)` is the only implementation here. **Hand-off to ent-kms:** that branch's customer-managed KEKs (AWS, GCP and Azure KMS) plug in as another `KeyWrapper`, which picks the enterprise's or org's KEK from the `enterprise` argument. A wrapped value starts with its backend's name (`hgs1:<backend>:`), so keys wrapped before a KEK was configured still open. Rewrapping them under the new KEK is a loop over `audit_subject_keys` that ent-kms can own. Revoking a customer's KEK then makes every person's audit data in that enterprise unreadable at once.

### Sealing happens after the insert

About 30 SQL functions write audit records, as well as the Go code. Only Go can unwrap a key, so the insert can't encrypt. Instead:

1. **At the insert**, the chain trigger draws a 32-byte salt for each role that has data. It computes a commitment for each role:

   `c = SHA-256(salt ‖ role ‖ 0x00 ‖ field₁ ‖ 0x00 ‖ field₂ …)`

   PostgreSQL text can't hold a NUL, so the separators are unambiguous. The trigger hashes the record's new canonical form, which carries the commitments and not the fields (below). The plaintext stays in the record's columns for now.
2. **The sealer**, the audit worker on every tick, takes the unsealed records in order. For each role it encrypts `{salt, fields}` under that person's key, writes the envelope to `audit_pii`, and blanks the columns and the salt. A narrow exception in the immutability trigger allows exactly this change.
3. **Readers** (the API, the export, streams, the org export, the Iceberg exporter) call `auditlog.Reveal`. It fills the blank columns back in from the envelopes, and marks a role whose key is gone as `shredded`.

Plaintext lives in the table for one worker tick. It lives in the WAL archive for the PITR window (below). Without a sealer configured (`secrets.None`), nothing is sealed. A shred then still blanks the fields, but backups keep plaintext until the window passes. `hagane serve` warns about this.

### The chain stays verifiable

The hash is still `sha256(prev_hash ‖ canonical)`. For a record written from 00520 on (`pii_version = 1`), the canonical form is:

```
["hagane-audit-v1", enterprise_id, seq, at_µs, event, operation, actor_id, actor_kind, on_behalf_of,
 credential_id, resource, approval_id, approved_by, detail, org_id, run, c_actor, c_on_behalf, c_approver]
```

Here `c_*` is the role's commitment in hex, or null when the role was empty. Verifying never needs the personal fields. `hagane_audit_verify` also checks each role that isn't sealed yet against its commitment, and that a sealed, shredded or empty role has nothing left in its columns. `Reveal` checks each envelope it opens against the commitment, so an envelope moved from another record or rewritten doesn't open as the record's. Sealing, re-encrypting under a new KEK and shredding all leave the hash alone. With the salt, anyone who can read a role can also check that what they read is what was chained. The org export and the Iceberg rows carry the salt for this, and `hagane audit verify` checks it. Without the salt, a commitment hides even a field as guessable as an IPv4 address.

**Records written before 00520** (`pii_version = 0`) were chained over their plaintext. Rehashing them would break every anchor already under Object Lock, so they keep their hashes and their plaintext until a shred or retention reaches them. A shred *redacts* such a record, in one transaction:

1. It checks the record's hash, so that what it redacts was intact.
2. It writes `rest_digest = sha256(canonical form without the personal fields)` to `audit_redactions`.
3. It blanks the person's fields.
4. It writes the shred's own record, `audit.subject.shredded`, which is chained the v1 way. Its detail carries `redactions_root`: a SHA-256 over the shred's `(seq, rest_digest)` pairs, in order.

`hagane_audit_verify` checks a redacted legacy record by its links (its `prev_hash` is the previous record's hash, and its hash is the next record's `prev_hash` and any anchor's), by its `rest_digest`, and by its shred's root. Every redaction must belong to a shred record in the chain, and that record's root must match. Changing a redacted record's other fields, its digest, or the set of redactions all show as a break. The cost is that a redacted legacy record's personal fields are no longer covered by its own hash. They are gone, and that is the point.

### The shred

`POST /enterprises/{enterprise}/audit-log/shreds` takes `{subject, reason, reference}`. `subject` is a login or a principal id, `reason` is required, and `reference` is optional, for example the GDPR request's number. It needs the new permission `enterprise.audit.shred`, which the owner role holds and no scope grants beyond `audit:admin`. An instance admin with no enterprise role uses `hagane audit shred --enterprise <slug> --subject <login|id> --reason …` on the server.

It is refused with 409 `legal_hold` while a hold covers the person:
- a hold on the enterprise;
- a hold on that user;
- a hold on an org that any of the person's records are about;
- a hold on a repo that any of the person's records are about.

Legal hold beats crypto-shred ([enterprise.md](../research/enterprise.md) #7). Otherwise, in one transaction, `hagane_audit_shred`:
1. destroys every key of the person's in the enterprise (`wrapped` set to NULL, `shredded_at` set);
2. deletes their envelopes;
3. blanks their roles in records not sealed yet, salts included;
4. redacts their legacy records;
5. records the shred in `audit_shreds`;
6. writes `audit.subject.shredded`, actor the admin (or `hagane` for the operator), with the reason, reference and counts, and the redactions' root.

New records about the person after the shred get a new key. The person may still be active.

**Sensitive operations for ent-passkeys' confirmation gate** (marked on `ent-all`):
- `shredAuditSubject` (this shred): `x-passkey: two-person` and `x-step-up`;
- `updateAuditLake` and `deleteAuditLake` (where the audit log goes, and with which credentials): `x-passkey: required` and `x-step-up`;
- the existing `createAuditStream`, `updateAuditStream`, `deleteAuditStream` and `updateAuditSettings` (retention);
- `hagane audit shred` is the operator's, on the host, and is outside the gate.

### Every copy

| Copy | After a shred |
|---|---|
| The live database | keys destroyed, envelopes deleted, unsealed and legacy fields blanked |
| API, NDJSON and CSV exports | `Reveal` gives blank fields and `shredded: [roles]` |
| SIEM streams | records not yet delivered go out blank, with `shredded`. The `audit.subject.shredded` record is streamed too, so the SIEM can delete its own copy. What it already has is beyond Hagane's reach |
| Org exports made later | blank, without salts; `hagane audit verify` reports the role as shredded and still checks the hash |
| Org exports made before | the customer's file. The shred record in the next export says what to delete |
| Iceberg tables | **rewritten** (part 2) |
| Backups and the WAL archive | after sealing, backups hold ciphertext and wrapped keys. A restore to before the shred replays it: the saved tail carries `audit.subject.shredded`, and reconcile applies it again (`hagane_restore_replay`) |

**The window.** For the PITR window (`HAGANE_BACKUP_WINDOW`, 14 days by default), the WAL archive and base backups still hold two things: the plaintext of records written before they were sealed, and the person's wrapped key, which OpenBao can still open. Within the window the data is beyond use, because any restore re-applies the shred. Once the window passes, it is in no copy at all. This is the "put beyond use" standard for backups. A customer-managed KEK (ent-kms) whose key the customer can revoke removes even the window.

## Part 2: Iceberg tables

### Library

[apache/iceberg-go](https://github.com/apache/iceberg-go) v0.8.0:
- It is an Apache project with monthly releases and Go 1.26-compatible.
- It writes Parquet through arrow-go, which Hagane's module graph already has.
- It does everything this needs: format-v2 tables, partitioned appends, copy-on-write overwrite with a filter (the shred), snapshot expiry that deletes files no longer referenced, and S3 IO with static or session credentials.

The alternatives were worse:
- arrow-go's Parquet writer with hand-written Avro manifests would reimplement Iceberg's metadata.
- A Java or Python sidecar would be one more runtime to ship.
- A REST catalog (Lakekeeper, Polaris) is mode B's, later.

The cost is the module graph: iceberg-go brings the gocloud blob drivers and the GCS and Azure SDKs.

### Catalog: Hagane's database, with Hadoop-layout metadata

Hagane keeps each table's current metadata location in its own Postgres (`audit_lakes.metadata_location`) and moves it by compare-and-set. That is iceberg-go's `CatalogIO`, about a hundred lines. Metadata is written as `metadata/vN.metadata.json`, with `metadata/version-hint.text` beside it, so path-based readers find the table without a catalog:
- DuckDB: `iceberg_scan('s3://bucket/prefix/audit_events')`;
- Spark's Hadoop catalog;
- Trino's `register_table`;
- Athena and Glue: register the table from its metadata file;
- Snowflake: an external Iceberg table on an object-store catalog.

A catalog the customer runs (Glue, a REST catalog) is later: commit there as well as here.

### Tables, layout and schema

One table, `audit_events`, under the enterprise's configured `s3://bucket/prefix`:
- format v2;
- partitioned by `day(at)` and `identity(enterprise_id)`;
- Parquet, zstd.

Its columns:

| Columns | |
|---|---|
| `seq`, `at`, `enterprise_id`, `enterprise`, `org_id`, `org`, `event`, `operation`, `resource`, `run`, `detail` (JSON text) | the record |
| `actor_id`, `actor_kind`, `actor`, `on_behalf_of`, `on_behalf`, `credential_id`, `approval_id`, `approved_by_id`, `approved_by`, `source_ip`, `user_agent` | who and where |
| `actor_subject`, `on_behalf_subject`, `approver_subject` | the key each role is under, for the rewrite |
| `actor_salt`, `on_behalf_salt`, `approver_salt` (hex), `shredded` | for checking commitments, and what was shredded |
| `pii_version`, `canonical`, `prev_hash`, `hash` | the chain, checkable from the table alone |

The signals' classes (`git.access` and the rest) are not exported in this slice. They come from the signals database, which has its own cursor, chain and retention, and a shred doesn't reach them yet ([Not done](#not-done)).

### Exactly once, across replicas, and resuming

- One exporter per enterprise at a time: a session advisory lock (`pg_try_advisory_lock`), held across the run's commits. A replica that doesn't get it skips the enterprise.
- A run reads `through_seq` and the metadata location from `audit_lakes`. It takes up to 10,000 records after `through_seq`, and appends them as one snapshot whose summary carries `hagane.through-seq` and `hagane.hash`. It then moves the pointer and `through_seq` together by compare-and-set (`hagane_audit_lake_commit`, on the generation and the old pointer). If the pointer moved, the commit fails and the new metadata file is removed.
- Opening the table, a run checks that the snapshot's `hagane.through-seq` isn't past Postgres's: the two move together, so a mismatch is an error, not a guess.
- A new warehouse is a new generation: the pointer and `through_seq` start again, and the exporter refuses to create a table where a `version-hint.text` already is.
- A crash after the files were written but before the pointer moved leaves files nothing references. The next run writes the batch again, so nothing is lost or written twice.
- `version-hint.text` is written after the commit. If writing it fails, the next run writes it again. Readers that use the hint are at most one commit behind.
- Runs happen every `interval` minutes (default 5), and sooner when 10,000 records are waiting.
- Retention (`hagane_audit_prune`) waits for an enabled lake export, as it waits for streams.

### Credentials

The config is per enterprise: `PUT /enterprises/{enterprise}/audit-log/lake`, which needs `enterprise.audit.write`. Two kinds of credentials:
- **`static`**: an access key and a secret. The secret is sealed like a stream's.
- **`web_identity`**: Hagane is the issuer. It signs a 15-minute RS256 token with its Actions OIDC issuer (`<url>/actions/oidc`, already published and already trusted by customers' clouds). The token has `sub = enterprise:<slug>:audit-lake` and `aud` as configured (default `sts.amazonaws.com`). Hagane exchanges it with `AssumeRoleWithWebIdentity` at the configured STS endpoint (default AWS's) for one-hour credentials. The customer's trust policy pins `sub` and `aud`. MinIO's STS takes the same call.

Encryption at rest is the bucket's default: SSE-KMS with the customer's key, and S3 Bucket Keys. iceberg-go's S3 IO sets no per-object SSE headers, so `kms_key_id` isn't a setting here. The guide says to set the bucket default.

### A shred rewrites the table

A shred marks each enabled lake export as owing a rewrite (`audit_lake_rewrites`). On its next run, for each owed shred, the exporter:
1. scans the rows whose `*_subject` columns name the person;
2. sets those roles' personal columns and salts to null and records them in `shredded`;
3. commits a copy-on-write overwrite with the same filter;
4. expires every earlier snapshot, which deletes the data files that held the person's data.

The chain columns don't change, so the table still verifies. This means:
- The exporter needs `s3:DeleteObject` on the table's prefix.
- The prefix can't be under Object Lock. Tamper evidence comes from the chain columns and Hagane's own anchors.
- Time travel reaches back only to the last shred.

Rows carrying ciphertext instead were rejected: a warehouse can't decrypt AES-GCM envelopes, so the table would be useless for "which address did this person sign in from".

## Part 3: more tables, more clouds, catalogs, hosted tables (00850)

Decided by Dan on 2026-12-30. Built on main bbcf859a.

### Signals and findings

An export can carry two more tables beside `audit_events`:

- **`signals`**: every security signal (`git.access`, `git.refused`, `lfs.download`, `registry.pull`, `archive.download`, `api.refused`, `credential.use`, `auth.grant`, `auth.break_glass`, `repo.*`, `workflow.changed`, `tag.moved`), one row each, with a `class` column. It is partitioned by `day(at)` and `identity(class)`, so a query for clones reads only the clones.
- **`security_findings`**: the findings as raised, as the `security.finding` stream class sends them. It is partitioned by `day(raised_at)`. A finding's later state (dismissed, resolved) isn't in the table; the API has it.

`tables` on the export lists them (`signals`, `security_findings`). `audit_events` is always exported, because retention waits on it. The default is none, as before.

Each table has its own cursor in `audit_lake_tables`, beside its metadata pointer:
- signals go by `(recorded_at, id)` from the signals database, a minute behind now, as a stream reads them;
- findings go by `(raised_at, id)`.

Its commit moves the pointer and the cursor together by compare-and-set, as `audit_events`' commit does, and each snapshot's summary carries the cursor (`hagane.through-at`, `hagane.through-id`). A new warehouse is a new generation for every table. The signals database keeps days, not years, so an export that has been failing for longer than that loses what aged out. The run sees the gap (the row its cursor names is gone) and says so in the table's `last_error`, shown in `table_status`.

**Shreds.**
- A shred rewrites the person's rows in both tables, as it does in `audit_events`. The filter is `principal_id` or `on_behalf_of` for signals, and `principal_id` for findings.
- In signals, the rewrite blanks `source_ip`, `user_agent`, `asn`, `country`, `city`, `detail` and the resolved logins. In findings, it blanks the logins, `source_ip` and `evidence`.
- The signals database itself isn't shredded yet (Not done). So the exporter also blanks, as it writes, the rows of anyone whose audit trail has been shredded in the enterprise. A table enabled after a shred doesn't carry the person's data back out.

### Storage: S3, GCS, Azure, and per-object keys

`warehouse` is one of:
- `s3://bucket/prefix`;
- `gs://bucket/prefix`;
- `abfss://container@account.dfs.core.windows.net/prefix`.

The table's files go through an IO of Hagane's own: iceberg-go's `blobfs` over a gocloud bucket that Hagane opens with its own HTTP client. That gives two things iceberg-go's IO lacks:

- **Egress at dial time.** Every connection goes through `egress.Client`, so a name that resolves to a private address later is refused then, unless the operator allows private addresses.
- **Per-object encryption** (`kms_key`):
  - S3: `x-amz-server-side-encryption: aws:kms` with the key and S3 Bucket Keys, set by middleware on `PutObject` and `CreateMultipartUpload`, so they are signed;
  - GCS: the CMEK `kmsKeyName` on each upload;
  - Azure: the encryption scope (`x-ms-encryption-scope`) on each blob write.

  Without `kms_key`, the bucket's default encryption applies, as before.

Credentials, by cloud:

| | `static` | `web_identity` (Hagane's Actions issuer signs; sub `enterprise:<slug>:audit-lake`) |
|---|---|---|
| S3 | access key and secret | `AssumeRoleWithWebIdentity` for `role_arn` (as before) |
| GCS | a service account's JSON key | workload identity federation: STS token exchange with `audience` (the provider's `//iam.googleapis.com/…`), then `service_account` impersonated if set |
| Azure | the storage account's shared key | a federated credential on an app registration: `tenant_id`, `client_id`, `audience` (default `api://AzureADTokenExchange`) |

Secrets are sealed in `secret` as before.

### The customer's catalog

As well as Hagane's own pointer, an export can keep a catalog the customer runs up to date (`catalog`):

- **`glue`**: the AWS Glue Data Catalog in `region` (`catalog_id` names another account's).
  - The table is created as `table_type=ICEBERG`.
  - Each commit sets `metadata_location`, with `previous_metadata_location` as Glue's optimistic check.
  - Glue uses the export's AWS credentials, so it needs an S3 warehouse.
- **`rest`**: any Iceberg REST catalog (Polaris, Lakekeeper, Nessie, Unity, Gravitino), at `uri`, with an optional `warehouse`. Credentials are a bearer `token`, or an OAuth2 client `credential` (`id:secret`) and `scope`.
  - The table is registered (`register`) at Hagane's current metadata file.
  - Each commit is forwarded as the same requirements and updates Hagane applied: `add-snapshot`, `set-snapshot-ref`, and on a shred `remove-snapshots`.

The catalog is always behind Hagane's own pointer, never ahead. If forwarding fails, or the catalog's table is at another metadata file, the next run syncs it:
- Glue: one `UpdateTable`;
- REST: drop the table (never purge) and register it again at the current file.

`catalog_synced_location` says where the catalog was last left, and `catalog_error` why it isn't there.

### Hosted tables and Hagane's REST catalog

`mode: hosted` writes the tables to Hagane's own bucket (`HAGANE_AUDIT_LAKE_HOSTED`, `s3://bucket/prefix`), under the enterprise's id. The export then has no warehouse or credentials of its own. Hagane writes with its own credentials (`AWS_*`, `HAGANE_AUDIT_LAKE_HOSTED_ENDPOINT`, `HAGANE_AUDIT_LAKE_HOSTED_PATH_STYLE`, `HAGANE_AUDIT_LAKE_HOSTED_REGION`) and its own key (`HAGANE_AUDIT_LAKE_HOSTED_KMS_KEY`). Hosted tables are S3 only for now.

Hagane serves a small, read-only **Iceberg REST catalog** at `/iceberg`, for hosted tables only. A customer-mode export is read from the customer's own bucket, or from their own catalog (above):

- **Client config:** `uri=https://<hagane>/iceberg`, `warehouse=<enterprise slug>`, `token=<a Hagane token>`. `GET /v1/config` answers with the enterprise's slug as the `prefix`.
- **Endpoints:**
  - `GET /v1/config`;
  - `GET /v1/{prefix}/namespaces`;
  - `GET`/`HEAD /v1/{prefix}/namespaces/hagane`;
  - `GET /v1/{prefix}/namespaces/hagane/tables`;
  - `GET`/`HEAD /v1/{prefix}/namespaces/hagane/tables/{table}`;
  - `GET …/tables/{table}/credentials`.

  Anything else is `405`, or `404` for a name the catalog doesn't have.
- **Who:** a Hagane bearer token whose principal holds `enterprise.audit.read` in the enterprise, through `audit:read` for tokens. Agents are refused, as on `getAuditLake`.
- **Vended credentials:** `loadTable` with `X-Iceberg-Access-Delegation: vended-credentials`, and `…/credentials`, answer with credentials that are:
  - **read-only** and **prefix-scoped**: `s3:GetObject` on the enterprise's prefix, and `s3:ListBucket` limited to it;
  - **short-lived**: an hour, from STS `AssumeRole` for `HAGANE_AUDIT_LAKE_HOSTED_READER_ROLE` with that session policy.

  Every vend is audited (`audit.lake.credentials_vended`). Without a reader role the catalog serves the metadata and no credentials.

### forge-operator

forge-operator's `Hagane` resource gains `spec.audit`:

- **`anchors`**: the Object Lock bucket, its endpoint, path style, credentials Secret and retention. These are the server's `HAGANE_AUDIT_ANCHOR_*`, `HAGANE_AUDIT_S3_*` and `AWS_*`.
- **`hosted`**: the hosted tables' bucket, endpoint, credentials, KMS key and reader role. These are the server's `HAGANE_AUDIT_LAKE_HOSTED*`.
- **`retentionDays`**: the enterprise's retention (`updateAuditSettings`).
- **`lake`**: the enterprise's export (`updateAuditLake`), with its secrets from Secrets.
- **`streams`**: SIEM streams by name (`createAuditStream`, `updateAuditStream`, `deleteAuditStream`), with their secrets from Secrets. The operator removes only the streams it made.

The operator's bot sets the last three through the API. So `updateAuditLake`, `deleteAuditLake`, `createAuditStream`, `updateAuditStream`, `deleteAuditStream` and `updateAuditSettings` are `x-passkey-service: allow`: with passkeys required, an enterprise's own service account may make them, and the record says `passkey_exempt: service_account`.

## Decisions taken

1. **Personal fields** are the five columns in three roles (actor: login, IP, user agent; on-behalf login; approver login). `detail` isn't covered. Ids stay, as pseudonyms.
2. **One key per person per enterprise**, plus one *unattributed* key per enterprise for records naming nobody Hagane knows. A failed sign-in's login is matched to a principal first.
3. **Keys wrapped by `secrets.Sealer`** (OpenBao Transit or the key file), behind `auditlog.KeyWrapper`, which is what ent-kms implements for customer KEKs.
4. **The chain is over per-role salted commitments** for records from 00520 on (`hagane-audit-v1` canonical form). It isn't over the ciphertext, which would have to exist at the insert, and only Go can encrypt.
5. **Seal after insert**: the worker encrypts within a tick, and the plaintext stays in the columns until then. The alternative, encrypting in PostgreSQL to a per-enterprise intake public key with pgcrypto, was rejected for now. It would add an extension, OpenPGP keys and a second key lifecycle, to protect only the window that the WAL archive has anyway.
6. **Records written before 00520 keep their hashes and plaintext**. A shred redacts them, with a per-record digest and a root in the shred record, so the chain still verifies. Rehashing them would break every anchor under Object Lock.
7. **The shred API** is `POST …/audit-log/shreds`, with a required reason and an optional reference. It needs a new permission, `enterprise.audit.shred`, which owners hold, and it is in the `audit:admin` scope. The operator has `hagane audit shred`.
8. **Legal hold refuses a shred** (409) when it is on the enterprise, on the user, or on an org or repo that any of the person's records are about.
9. **A shred destroys keys and deletes envelopes.** Destroying the key is what reaches the copies; deleting the envelopes cleans the live database. Records written about the person afterwards use a new key.
10. **The database writes `audit.subject.shredded`** in the shred's transaction, carrying the root. The API handler doesn't write a second record.
11. **Restores replay shreds** from the saved tail, through a wrapper around 00211's `hagane_restore_replay`, which keeps its name. The PITR window is stated as the limit for backups and the WAL archive.
12. **Iceberg: iceberg-go v0.8.0, mode A (the customer's bucket), Hagane's database as the catalog**, with Hadoop-layout metadata for path-based readers. Glue and REST catalogs are later.
13. **One table, `audit_events`**, partitioned by day and enterprise, in format v2 with zstd Parquet. Signals aren't in this slice.
14. **Exactly once** comes from an advisory lock, a compare-and-set pointer in Postgres, and `hagane.through-seq` in each snapshot's summary. A batch is at most 10,000 records, and runs are every 5 minutes by default.
15. **Credentials are static or web identity.** For web identity Hagane's Actions OIDC issuer signs `sub = enterprise:<slug>:audit-lake`, which is exchanged with `AssumeRoleWithWebIdentity`. Encryption at rest is the bucket's default SSE-KMS.
16. **A shred rewrites the Iceberg table** (copy-on-write, then snapshot expiry that deletes the old files) instead of the table carrying ciphertext. The table's prefix needs delete and can't be under Object Lock.
17. **Retention waits for the lake export**, as it waits for streams.
18. **The passkey gate** (ent-passkeys) should cover the shred, the lake config's update and delete, and the existing stream and retention changes.

## Not done

- **`detail` fields with personal data.** These events still carry a login or an email in `detail`: `repo.collaborator.*` (`login`), `project.collaborator.*` (`collaborator`), invitations (`email`). Moving them would mean changing the restore's replay, which reads them.
- **Shredding the signals database** itself. The lake's `signals` table is rewritten, and shredded people's rows are blanked as they're exported (part 3), but the signals database keeps them until its own short retention removes them.
- **A tombstone in the anchor bucket**, which would let a restore with no saved tail still replay a shred.
- **Hosted tables on GCS or Azure**, and vended credentials for them (downscoped tokens, SAS). Hosted tables are S3 only.
- **SigV4 for REST catalogs** (Glue's and S3 Tables' Iceberg REST endpoints). Use `catalog: glue` for Glue.
- **Snapshot expiry on a schedule.** Old snapshots are expired at a shred's rewrite only, so a table that is never rewritten keeps every snapshot in its metadata, which grows with each commit (one per run that had something to write).
- **Real clouds.** Part 3 is tested against MinIO (with its KMS), fake-gcs-server, Azurite, a fake Entra ID, a fake Glue and a fake REST catalog; never against AWS, GCP or Azure themselves.
- **DuckDB in CI.** The lake tests read the table back with iceberg-go's scanner, against MinIO. They also read it with DuckDB's `iceberg_scan` when `HAGANE_TEST_DUCKDB_PYTHON` names a Python with the `duckdb` package (tried with DuckDB 2.0.1); CI doesn't set it.
- **A shredded person's subject id stays** in `audit_shreds`, `pii_subjects` and the table's `*_subject` columns: an id, a pseudonym, that the rewrite and a later shred need.
