# Customers' own keys: AWS KMS, Cloud KMS, Key Vault and OpenBao (design, 2026-12-28)

docs/research/enterprise.md item 12 asks for envelope encryption: a key-encryption key (KEK) in the customer's KMS, and data-encryption keys (DEKs) per org and per repo, so that revoking the KEK locks the tenant cleanly. This page says what Hagane does on branch `ent-kms`, what it leaves to later, and why.

## 1. What there is today

- **Sealed DB fields** (`internal/secrets`). The secrets Hagane must use, not just check, are sealed with one instance-wide key: OpenBao's Transit engine (`hagane-secrets`), or a key file for development. A sealed value is `hgs1:<backend>:<ciphertext>`, and its associated data names the table, column and row (`secrets.AAD`), so a value copied to another row opens to nothing. Sealed today: identity providers' client secrets and SAML SP keys, audit streams' secrets, webhooks' secrets, Actions secrets and environment secrets, import connections and app flows, org import sources, repo mirrors' credentials, Jira and Slack connections.
- **Tokens** are never stored: credentials keep a SHA-256 of the secret, so there is nothing to encrypt.
- **Blobs** (`internal/blobstore`): LFS objects, Actions artifacts and caches, release assets, issue and chat attachments and org-import archives go to S3 (or a directory) in the clear. Encryption at rest is whatever the bucket does.
- **Registry and package blobs** are written by distribution, which Hagane fronts (registry.md). Hagane never sees them at rest.
- **gitdb** keeps live git data on LUKS2 volumes and encrypts its backup bundles client-side under a per-org KEK of its own (gitdb design §11.8: OpenBao Transit, AWS KMS or a key file).

So the hierarchy has one level: every enterprise's secrets are sealed by the operator's key, and nothing a customer holds can lock them.

## 2. The key hierarchy

```
KEK, one per enterprise            in the customer's KMS (aws | gcp | azure),
  │                                a named OpenBao Transit key (openbao), or
  │                                the instance's secret store (instance)
  ├── DEK, enterprise scope        wrapped by the KEK; for the enterprise's own
  │                                secrets (identity providers, audit streams)
  │                                and its LFS objects
  ├── DEK, org scope (one per org) wrapped by the KEK; for everything an org or
  │                                its repos own
  └── (repo scope, reserved)       for gitdb (§8)
```

- A DEK is 32 random bytes, used with AES-256-GCM. It is wrapped by the KEK with associated data that names the DEK's id, its enterprise and its scope (`hagane:dek:<id>:<enterprise>:<scope>:<scope id>`), so a wrapped DEK moved to another row or tenant doesn't unwrap.
- `tenant_keys` holds each enterprise's KEK: provider, key, how to reach it, and its state. `tenant_deks` holds the wrapped DEKs, one current per scope and any number retired. Only an enterprise that has configured a KEK has DEKs: the rest seal exactly as today.
- An enterprise's KEK can be one of:
  - `aws`: a KMS key ARN (or alias ARN). `Encrypt`/`Decrypt` with the associated data as the encryption context.
  - `gcp`: a Cloud KMS `projects/…/locations/…/keyRings/…/cryptoKeys/…` symmetric key. `Encrypt`/`Decrypt` with additional authenticated data, and CRC32C checks both ways as Google asks.
  - `azure`: a Key Vault or Managed HSM key URL. `wrapKey`/`unwrapKey` with RSA-OAEP-256. RSA wrapping takes no associated data, so the wrapped payload is the DEK followed by SHA-256 of the associated data, checked on unwrap.
  - `openbao`: a named key on the instance's OpenBao Transit (`HAGANE_BAO_ADDR`), other than `hagane-secrets`, so it can be disabled alone. This is the "OpenBao works now" of the roadmap, made per tenant, and it is how an HSM is reached too: OpenBao's PKCS#11 seal and managed keys sit behind Transit.
  - `instance`: the instance's secret store, whatever it is. An enterprise never chooses it: it is what removing a KEK leaves (§5).

## 3. What is encrypted, and how

### 3.1 DB fields

`kms.Keyring` is a `secrets.Sealer` that wraps the instance's: it is what `serve` hands to the server, the Actions service, the login flow, the webhook and audit workers and export.

- **Sealing** asks the context for a scope (`secrets.ForOrg`, `secrets.ForEnterprise`). `authorize` sets it for every API request from the resource it has just checked: a repo's org, an org, or the enterprise. When the scope's enterprise has a KEK, the value is sealed under the scope's current DEK, as `hgs1:dek:<dek id>:<nonce‖ciphertext>`, with the same associated data as before. Otherwise it goes to the instance's store as today. A request whose enterprise has a KEK that is unavailable gets `tenant_key_unavailable`: it never falls back to the instance's key.
- **Opening** needs no scope: the value names its DEK, and the DEK's row names its enterprise and KEK.
- No call site's associated data changes, so a value sealed before still opens, and `hagane secrets migrate` still finds legacy plaintext.

### 3.2 Objects in S3: client-side envelope encryption

`blobstore.Encrypted` wraps the store. On `Put` in a scope whose enterprise has a KEK, the blob is written as a stream of AES-256-GCM chunks under a per-object key derived from the scope's DEK. On `Get` the header says which DEK; a blob without the header is one written in the clear, before, and is returned as it is.

```
"HGE1" ‖ version (1) ‖ DEK id (16) ‖ salt (32)              header, 53 bytes
chunk_i = AES-256-GCM(K, nonce = i (8, big-endian) ‖ last (4), 64 KiB of plaintext, aad = header ‖ key)
K = HKDF-SHA256(DEK, salt, "hagane blob v1")
```

The object's key (its path) and the header are in each chunk's associated data, so a blob copied to another key, or chunks reordered, dropped or cut off, fail to open. The overhead is 53 bytes plus 16 per 64 KiB.

The scope comes from the context as for DB fields. LFS objects are the enterprise's (their keys are `lfs/<enterprise>/…`, shared by its repos), so they use the enterprise DEK; everything else the org DEK of the repo that owns it.

**Why not SSE-KMS.** SSE-KMS was the obvious alternative and is rejected as the mechanism:

- It works only when the store is AWS S3 and the customer's key is AWS KMS in the bucket's region. A customer with a Cloud KMS or Key Vault key, or an install on MinIO, R2 or GCS, would get nothing. Client-side encryption is one code path for every provider and every store.
- With SSE-KMS it is S3, not Hagane, that holds the grant on the customer's key, and whoever can read the bucket through S3 reads plaintext. Client-side, the bucket (and its backups, replicas, and anyone who obtains its credentials) holds only ciphertext.
- Revocation is the same either way (the next unwrap is refused), but client-side it shows up in one place, Hagane's keyring, which fails closed and tells the admins.
- SSE-C (customer-provided keys per request) also needs the key on every request, so it breaks the same presigned URLs, and MinIO refuses it over plain HTTP.

The cost: Hagane can't hand a client a presigned S3 URL for an encrypted object, so **LFS direct-to-S3 (lfs.md §3) is off for an enterprise with a KEK**, and its LFS goes through Hagane. AES-GCM runs at gigabytes per second on AES-NI and ARMv8 hardware, so the CPU is small next to the network. A bucket's own SSE-S3 or SSE-KMS can stay on underneath as a second layer.

### 3.3 Registry and package blobs: not in this branch

distribution writes them, by digest, shared across every repo that pushes the same layer (and cross-repo mounts depend on that). Encrypting them per tenant means either per-tenant storage for distribution (a `rootdirectory` or bucket per enterprise, each with SSE-KMS under the customer's key), or Hagane writing the blobs itself. Both are a registry change of their own. What works now is instance-wide: distribution's S3 driver takes `encrypt: true` and `keyid: <KMS key>`, and registry.md says so. This is listed under "not done" (§10).

## 4. Fail closed: the tenant key unavailable state

- **The state.** `tenant_keys.state` is `available` or `unavailable`, with `state_reason` and `state_changed_at`. It turns `unavailable` when the KMS refuses (key disabled, scheduled for deletion, destroyed, access denied, not found) at once, and after three checks in a row when the KMS can't be reached. It turns back on the first check that succeeds.
- **The check.** Each `serve` process's key worker, every minute, under an advisory lock so that one replica does it, unwraps one of each enterprise's current DEKs (its enterprise-scope one if it has one): the exact permission Hagane needs, rather than a describe call that a key policy may allow while it denies decrypt.
- **Requests.** While an enterprise is unavailable, every API operation on its repos, orgs, teams, projects or the enterprise answers **503 `tenant_key_unavailable`**, "This enterprise's key is unavailable: its data can't be read until an owner restores access to the key", except reading and changing the key itself, and operations on the caller themselves (so an admin can still read the notice and sign in). Git over HTTP (by the owner's enterprise, whoever asks), LFS and the registry's credentials refuse the same way. **Git over SSH is not locked**: it goes to gitdb directly, which doesn't know about tenant keys; gitdb would need to ask Hagane, or Hagane to revoke the enterprise's git tokens and keys while it is locked (§10). Any seal or open that reaches the keyring for that enterprise fails with the same error, so a worker (webhook delivery, audit streaming, mirrors) stops rather than delivering without its secret.
- **Health.** `hagane_tenant_keys{state}` is a gauge on `/metrics`, `GET /enterprises/{enterprise}/keys` shows the state, the last check and its error, and `hagane kms status` prints them for every enterprise.
- **Audit.** Setting, rotating and removing a KEK are audited by the API (`tenantkey.set`, `tenantkey.rotated`, `tenantkey.removed`). The worker writes `tenantkey.unavailable` and `tenantkey.available` as the system.
- **Notifications.** Each change of state puts an access entry (kind `tenant_key`) in the inbox of everyone holding `enterprise.keys.write`.

## 5. Rotation, change and removal

- **Rotate the KEK** (`POST …/keys/rotate`). Every DEK is unwrapped and wrapped again, so it is under the KEK's newest version (AWS, Cloud KMS and Key Vault all encrypt with the primary version). After that the customer can disable old versions. The ciphertexts in Postgres and S3 don't change. The DEKs are few (one per org, plus one), so this is done in the request, in one transaction.
- **Rotate the DEKs** (`POST …/keys/rotate` with `deks: true`). Each scope gets a new current DEK; the old ones are retired, still unwrappable. **Re-encryption is lazy**: the key worker re-seals, a batch at a time, DB values under a retired DEK, and values the instance's store sealed before the KEK was set, so that an enterprise that sets a KEK ends up with all its sealed fields under it. Blobs keep the DEK they were written under until they are rewritten or deleted: re-writing every object in S3 would cost more than it buys, since the KEK, which still wraps the retired DEKs, is what locks them.
- **Change the KEK** (`PUT …/keys` when there is one). The old and new keys must both work: every DEK is unwrapped with the old and wrapped with the new, in one transaction, then the old can be revoked.
- **Remove the KEK** (`DELETE …/keys`). The DEKs are wrapped again under the instance's store (`instance`), so nothing needs decrypting and the customer's key can then be revoked without locking anything. It needs a working instance store and a working customer key.
- Losing the KEK for good is crypto-shredding of the enterprise. That is the point, and the API's description says so.

## 6. Caching

- Unwrapped DEKs and each enterprise's KEK state are kept in the process's memory only, never in Valkey (caching.md rule 5), for at most **two minutes**.
- Any change to `tenant_keys` or `tenant_deks` sends `NOTIFY hagane_auth, 'k:<enterprise>'` from a trigger, and the auth cache's listener, which every `serve` process runs, drops that enterprise's entries. So a state change by the worker on one replica locks every replica at once, and the TTL bounds it if a listener is down, or if `HAGANE_AUTH_CACHE=off` runs no listener at all.
- A KMS call is made at most once per DEK per TTL per process, and once per enterprise per minute by the checker.

## 7. Reaching each cloud

No API accepts a long-lived cloud key: credentials come from where the process runs.

- **AWS**: the default chain (EKS Pod Identity or IRSA's web identity token, ECS or EC2 instance roles). For a key in the customer's account, `role_arn` (and `external_id`) are assumed with STS from those credentials; otherwise the key policy grants Hagane's own role directly. `region` defaults to the ARN's.
- **GCP**: Application Default Credentials (GKE Workload Identity, or a workload identity federation config file in `GOOGLE_APPLICATION_CREDENTIALS` on another cloud). For a key in the customer's project, `service_account` is impersonated (the customer grants Hagane's identity `roles/iam.serviceAccountTokenCreator` on it, and it `roles/cloudkms.cryptoKeyEncrypterDecrypter` on the key).
- **Azure**: `DefaultAzureCredential` (AKS workload identity, or a managed identity). For a key in the customer's tenant, `tenant_id` and `client_id` name a multi-tenant app the customer has consented to, and Hagane authenticates as it with its workload identity token as a federated credential.
- **OpenBao**: Hagane's existing token file.

## 8. gitdb (design only)

What can be done in gitdb without a change of its trust model:

- **Backup bundles** already use a per-org KEK (gitdb §11.8). The change is a fourth `OrgKEKs` backend, `hagane:`, in which the reconciler asks Hagane (over the gRPC it already serves to Hagane, the other way round) to wrap and unwrap a bundle DEK for gitdb org N. Hagane maps the org to its enterprise and wraps under a repo-scope DEK, so the customer's KEK covers backups and revoking it makes them unrestorable. The `repo` scope in `tenant_deks` is reserved for this.
- **Live git data** stays on LUKS2. Per-tenant encryption of packfiles on the nodes would put a KMS on git's hot path, or keys on every node, and git mmaps packs. Revocation locks git access through Hagane (§4), which is a lock, not a crypto lock: someone with the node's disks unlocked can still read them. The research item says "covering gitdb", and this is the gap; it is stated in the API description.
- Nothing is built in gitdb in this branch.

## 9. Hand-offs

- **ent-audit** keeps per-person crypto-shred keys behind an interface that today's sealing wraps. If that interface seals each person's key with the `secrets.Sealer` it is given, under `secrets.ForEnterprise(ctx, enterprise)`, the keyring puts it under the enterprise's DEK, so the enterprise's KEK covers it with no change on either side. Shredding a person then stays deleting their sealed key; revoking the KEK locks every person's at once. If ent-audit wants a DEK row per person instead, `tenant_deks.scope` takes a new value (`person`) in a migration of its own. On `ent-all`, `auditlog.SealerWrapper` seals and opens each person's key under `secrets.ForEnterprise(ctx, enterprise)`, and the server, the audit worker and the export all get the keyring; `TestAuditShredKeyUnderTheKEK` shows a refused KEK makes the key unreadable.
- **ent-passkeys** adds a passkey confirmation for sensitive admin operations. These should need it: `setTenantKey` (setting or changing a KEK), `rotateTenantKey`, and `deleteTenantKey` (removing it). Reading the key's state should not. On `ent-all`: `setTenantKey` and `rotateTenantKey` are `x-passkey: required`, `deleteTenantKey` is `two-person`; setting and removing are `x-step-up` too.

## 10. Not done in this branch

- Org-level KEKs ("and perhaps an org"): the KEK is per enterprise. An org override is a column on `tenant_keys` keyed by org, and the keyring's lookup already goes by scope.
- PKCS#11 directly: through OpenBao.
- Registry and package blobs (§3.3), and gitdb (§8).
- A sweep that re-encrypts blobs written in the clear before a KEK was set.
- The UI: the API, `hags api` and the inbox entry are there; a settings page is not.
- Locking git over SSH (§4).
- Instance DEKs under `instance` are wrapped by the instance store; `hagane secrets migrate` from a key file to OpenBao doesn't rewrap them yet.

## Steps

| Step | What | Status |
|---|---|---|
| K1 | `internal/kms`: the KEK interface, the AWS, Cloud KMS, Key Vault, OpenBao and instance providers | Built on ent-kms |
| K2 | The keyring (a `secrets.Sealer`), its cache and the `hagane_auth` notice; tables (00530) | Built on ent-kms |
| K3 | `blobstore.Encrypted` and the scope from `authorize` | Built on ent-kms |
| K4 | API: get, set, rotate, remove; the lock; LFS direct off | Built on ent-kms |
| K5 | The key worker: checks, state, audit, notifications; lazy re-encryption (00531) | Built on ent-kms |

## Decisions taken

For Dan to review:

1. **The KEK is per enterprise**, DEKs per org and one per enterprise. Org-level KEKs wait.
2. **Five providers**: AWS KMS, Cloud KMS, Key Vault (RSA-OAEP-256 wrap with the associated data's hash inside), a named OpenBao Transit key, and the instance's store as what removal leaves. HSMs via OpenBao, not PKCS#11 in Hagane.
3. **DB fields keep their associated data** and gain a backend, `hgs1:dek:<id>:`, so nothing that seals changes but where the scope comes from: `authorize` tags the request.
4. **S3 objects are encrypted client-side** (chunked AES-256-GCM under a per-object key from the scope's DEK), not with SSE-KMS or SSE-C, for the reasons in §3.2; LFS direct-to-S3 is off for an enterprise with a KEK.
5. **Registry and package blobs are not encrypted per tenant** in this branch; instance-wide SSE-KMS on distribution's bucket is documented instead.
6. **Fail closed**: a KMS refusal makes the enterprise unavailable at once, three failed checks in a row when the KMS can't be reached; while unavailable, its API operations, git over HTTP, LFS and the registry answer 503 `tenant_key_unavailable` (git over SSH not yet), except the key's own operations and the caller's own.
7. **DEKs are cached two minutes**, in memory only, dropped across replicas by `NOTIFY hagane_auth 'k:<enterprise>'`.
8. **Rewrap eagerly, re-encrypt lazily**: KEK rotation, change and removal rewrap the DEKs in the request; DEK rotation retires DEKs and the worker re-seals DB values in batches; blobs keep their DEK.
9. **No long-lived cloud keys** in the API: ambient workload identity, with an optional role to assume, service account to impersonate, or app to federate into, for a key in the customer's own account.
10. **gitdb** is design only: backups through a `hagane:` KEK backend later; live data stays on LUKS2, and the lock is Hagane's refusal.
11. **The passkey gate**, when ent-passkeys lands, covers setting, rotating and removing a KEK.
