# Pull-based SIEM: audit and events as Iceberg tables on S3 (2026-12-20)

Push delivery (HTTPS/JSON, syslog, Splunk HEC) suits real-time alerting. Large customers increasingly want the opposite: **land the data in their own lake and query it with their own engines.** Examples are Athena, Trino, Spark, Snowflake, Databricks and BigQuery, plus SIEMs that read from a lake. Iceberg tables on S3 serve both needs from one copy, with no per-SIEM connectors to maintain.

This also answers the read-and-clone audit volume problem (enterprise.md #8). GitHub keeps git events for only 7 days because of volume. Parquet on object storage is cheap enough to keep them for as long as the customer's retention policy says.

## Shape

- **Source:** the same outbox and audit consumers as push delivery (architecture §4.5). The exporter is one more cursor-based consumer.
- **Tables:** one Iceberg namespace per enterprise tenant.

  | Table | Contents | Volume |
  |---|---|---|
  | `audit_events` | the audit catalogue (`x-audit`): authn, permissions, admin, overrides, SCIM, agents, pushes, merges, secrets, settings | low |
  | `git_access` | the read and clone class from the gitdb router (clone, fetch, archive, LFS, raw downloads) | high |
  | `events` (optional) | the domain event catalogue: issues, PRs, reviews, runs | medium |
  | `usage` (later) | usage-metering events | medium |

- **Schemas:**
  - Generated from the OpenAPI event schemas, the same source as webhooks and `x-audit`.
  - Iceberg schema evolution is **additive only**, and oasdiff rules in CI enforce it.
  - Common columns: `tenant_id`, `org_id`, `occurred_at`, `event`, `actor` (principal id, kind), `on_behalf_of`, `auth_method`, `token_id`, `source_ip`, `user_agent`, `request_id`, `payload` (variant/JSON).
- **Layout:**
  - Partitioned by `day(occurred_at)` and `event_class`.
  - Parquet with zstd compression.
  - A commit lands every N minutes or at a size threshold, whichever comes first. Latency is minutes; real-time alerting uses push.
- **Exactly-once:** each Iceberg commit records the last outbox sequence in the snapshot summary. On restart the exporter reads it back and resumes. A crash can't duplicate or drop a batch.

## Two pull modes

### A. Customer-owned bucket (recommended first)
We write into **the customer's bucket**, with **their KMS key**, and **they own the catalog**: Glue, S3 Tables, Polaris, Unity or anything that speaks Iceberg REST.

- **No static credentials. OIDC federation from our issuer:**
  - Each tenant has its own OIDC issuer (per cell: enterprise.md #9).
  - The customer's cloud trusts it: an AWS IAM role via `AssumeRoleWithWebIdentity`, a GCP Workload Identity Federation pool, or an Azure federated credential.
  - The trust policy pins `sub` (for example `tenant:<id>:exporter`) and `aud`.
  - Self-hosted installs on MinIO or other S3-compatible stores use the same STS web-identity flow.
- **Least privilege:**
  - Write-only to the table prefix.
  - `kms:GenerateDataKey` and `kms:Encrypt` on their key. No decrypt is needed for append-only writes. Verify this for manifest reads before relying on it: committing may need to read previous metadata, so check the minimal grant in the spike.
- **Why first:**
  - The customer holds the data and the key.
  - It is their DORA exit-strategy evidence.
  - We operate no query surface.

### B. Hosted tables with a REST catalog (later)
For customers without a lake. We host the tables in our bucket, in the tenant's cell, under a per-tenant prefix, and expose an **Iceberg REST catalog**.

- **Authn:** the client presents a token from its own IdP or workload identity (OIDC). It is exchanged for a catalog token (RFC 8693 token exchange), with the same federation trust as mode A in reverse.
- **Credential vending:** the catalog returns **short-lived, read-only, prefix-scoped** storage credentials (`X-Iceberg-Access-Delegation: vended-credentials`), so engines never hold long-lived keys.
- **Catalog:** run an existing Iceberg REST catalog rather than writing one. Candidates are Lakekeeper (Rust, OIDC, credential vending, Kubernetes-native) and Apache Polaris. **Spike.**

## Encryption
- **SSE-KMS with the tenant's KEK.**
  - In mode A it is the customer's key.
  - In mode B it is the tenant's BYOK key from the envelope hierarchy (enterprise.md #12).
  - Revoking the key makes the export unreadable, the same as the rest of the tenant's data.
- **S3 Bucket Keys** keep KMS request costs down at the `git_access` volume.
- **Column-level protection (later):** Parquet modular encryption for sensitive columns (IP, user agent, emails). Iceberg's native table encryption is still maturing; track it.
- TLS everywhere. Writers are FIPS 140-3 builds (enterprise.md #13).

## Integrity, retention and privacy
- **Tamper evidence:**
  - Each row carries `chain_seq`, `hash` and `prev_hash` from the audit hash chain.
  - Each commit writes a signed manifest (chain head, snapshot id, row count) under S3 Object Lock.
  - A `verify` CLI recomputes the chain from the table and checks it against the anchors.
  - The `git_access` class is batch-anchored rather than chained row by row.
- **Append-only:**
  - The exporter never issues overwrite or delete operations.
  - Compaction rewrites files, but the originals stay under Object Lock until their retention ends.
- **Retention:**
  - Retention is snapshot expiry plus partition drop, driven by the hierarchical retention policy.
  - **Legal hold blocks expiry** (and crypto-shred: architecture §8).
- **GDPR erasure versus immutable audit:**
  - Rows hold **pseudonymous principal ids**.
  - A separate `principals` mapping table (id → username, email) is the only place personal data lives, and erasure deletes or shreds the mapping.
  - The chain stays intact.
  - Erasure is refused while a legal hold covers the subject.
- **Residency:**
  - In mode B data stays in the tenant's cell.
  - In mode A, policy can restrict the destination bucket's region, checked at configuration time and on each session.

## Open questions for spikes
1. **Writer:** apache/iceberg-go append and commit maturity, compared with committing through a REST catalog, or writing Parquet with arrow-go and committing through the catalog.
2. **Catalog for mode B:** Lakekeeper or Polaris. Check OIDC token exchange, vended credentials on S3, GCS and Azure, and multi-tenant isolation.
3. **Minimal KMS and S3 grants** for an append-only Iceberg writer in mode A.
4. **SIEM-side readers:** which SIEMs read Iceberg on S3 natively today, and which need a lake engine in between. Verify per vendor before promising it.
5. **Cost model** for `git_access` at large-tenant clone rates (file counts, commit frequency, compaction).
