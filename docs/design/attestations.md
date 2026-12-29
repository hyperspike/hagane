# Signed attestations for the registry

*Design, 2026-12-27. The "Later" row of [the registry](registry.md) §10. Dan's decision of 2026-12-27: Hagane signs with **a key of its own**, not keyless; running our own Fulcio and Rekor was rejected. A1–A3 (§11) are built (00331); §12 says what was checked and how.*

[Provenance](registry.md#7-what-hagane-adds) already records which run pushed each image, but only Hagane's pages can show it. An attestation is the same fact, **signed**, so that anyone can check it away from Hagane: `cosign`, a Kubernetes admission controller, a buyer's scanner.

**The main choices:**

1. **Hagane writes the provenance from its own records**: the push's run, workflow, commit, job, runner, who pushed and on whose behalf. Nothing comes from the runner, so a runner can't forge it.
2. **One key of Hagane's own** signs every attestation: ECDSA P-256, sealed in the database or kept in a file (§2). Its public half is published at a well-known URL and printed by `hagane attest-key`.
3. **Sigstore bundles** (v0.3), each holding a DSSE envelope over an in-toto v1 statement, stored as **OCI referrers** of the image (`artifactType application/vnd.dev.sigstore.bundle.v0.3+json`). That's what cosign 3, Kyverno and policy-controller look for.
4. **Automatic for jobs and agents.** Every manifest a job or an agent pushes gets SLSA v1 provenance. A push never fails because signing did; a worker tries again.
5. **Jobs can ask for more**, as with GitHub's `actions/attest-build-provenance`: `POST /repos/{owner}/{repo}/attestations` with a subject digest and a predicate type, under `permissions: attestations: write`.
6. **Keyless later, without signing again.** The bundle has the same format either way. Adding Fulcio and Rekor later changes how *new* bundles are signed. The old ones still verify with the key, and their envelopes can be logged to a Rekor afterwards.

## 1. What is signed

An **in-toto v1 statement** (`https://in-toto.io/Statement/v1`): one subject, which is the manifest's digest (or the artifact's, §5), a predicate type and a predicate. It is wrapped in a **DSSE envelope** (`payloadType application/vnd.in-toto+json`). The signature is ECDSA over DSSE's pre-authentication encoding of the payload, with SHA-256, in ASN.1 DER, as cosign and sigstore-go expect.

The envelope goes in a **Sigstore bundle v0.3** (`application/vnd.dev.sigstore.bundle.v0.3+json`):

```json
{"mediaType": "application/vnd.dev.sigstore.bundle.v0.3+json",
 "verificationMaterial": {"publicKey": {"hint": "<key id>"}, "tlogEntries": [], "timestampVerificationData": {}},
 "dsseEnvelope": {"payload": "<statement, base64>", "payloadType": "application/vnd.in-toto+json",
                  "signatures": [{"sig": "<base64>"}]}}
```

- The **key id** is the SHA-256 of the public key's SubjectPublicKeyInfo DER, in hex: the convention of Sigstore's trusted roots. It's only a hint. A verifier checks with the key it was given, not one the bundle names.
- **The DSSE signature carries no `keyid`.** DSSE verifiers skip a signature whose keyid isn't the one they compute for their key, and each tool computes its own: with Sigstore's id there, cosign 3.1.7 found no matching signature. The bundle's hint is enough.
- No transparency log entry and no timestamp: there is no Rekor. A verifier is told so (§7), since by default cosign requires both.
- **Keyless compatibility.** A keyless bundle differs only in `verificationMaterial`: a certificate instead of a hint, plus log entries. The envelope, statement and predicate stay the same, so policies written against the statement don't change. An old envelope can be submitted to a Rekor later as a DSSE entry with the public key. Its bundle then gains a `tlogEntries` element, and nothing is signed again.

## 2. The key

**ECDSA P-256.** It's what cosign's `generate-key-pair`, Kyverno and policy-controller all handle, and what the registry's own token key is already.

Two places to keep it, as the licence key and the registry's token key have:

| | Where the private key is | Rotating | For |
|---|---|---|---|
| **The database** (default) | `attestation_keys.private_key`, **sealed** with Hagane's secret store (`internal/secrets`: the key file or OpenBao Transit), AAD `attestation_keys/private_key/<key id>` | `hagane attest-key rotate` | Most installs |
| **A file** | `HAGANE_ATTEST_KEY=/path/key.pem`, a PKCS #8 PEM made by `hagane attest-key generate <file>` (mode 0600) | Make a new file and point the variable at it | Those who keep keys apart from the database, or hand one to an HSM later |

- **Without a secret store** (neither `HAGANE_BAO_ADDR` nor `HAGANE_SECRETS_KEY_FILE`, so `none`), no key is made: attestations are off, and the server logs that once. Pushes go on, and attestations wait as pending (§3). Hagane never keeps an attestation key in clear.
- **Every key that ever signed is in `attestation_keys`**, the file's too (public half only, `source = 'file'`), so every published key is listed in one place.
- **Which key signs:** with `HAGANE_ATTEST_KEY`, the file's. Otherwise the newest of the database's that isn't retired. Each replica reads them again every minute, so a rotation reaches all of them within a minute. Both keys are published in the meantime, so no attestation fails to verify.
- **Rotation keeps old keys published**, unlike the token keys, which are retired after eight hours. An attestation is checked for as long as its image is deployed, so its key must stay findable. `rotate` makes a new key and **retires** the old one: it stops signing, and stays published.
- **Revoking** (`hagane attest-key revoke <key id>`) is for a key that leaked. The key is no longer published, and Hagane's own pages and API show its attestations as unverified. Verifiers that copied the key keep trusting it until they're told (§8). Revocation is audited (`attestation.key.revoked`), and so is rotation (`attestation.key.rotated`).
- **OpenBao Transit signing**, where the private key never leaves OpenBao, is a later slice (A4). Transit keeps every version of a key, so it fits rotation without retirement. Sealing in the database is the first step.

**Published:**

| | What |
|---|---|
| `GET /.well-known/hagane/attestation.pub` | The key that signs now, PEM. What `cosign --key` takes |
| `GET /.well-known/hagane/attestation-keys/<key id>.pub` | Any published key, retired ones too |
| `GET /.well-known/hagane/attestation-keys.pem` | Every published key, one PEM after another |
| `GET /api/v1/attestations/keys` (`listAttestationKeys`) | The same as JSON: id, PEM, created, retired, and whether it signs |
| `hagane attest-key public` | The signing key, PEM, from the database or the file |

None needs signing in: a public key is public.

## 3. Which pushes get provenance

**Every manifest that a job or an agent pushes**, the first time it's pushed to that package:

- a **job's** token (`hgj_`): any run, an agent's run included;
- an **agent's** own token or SVID, or a WAG agent's grant;
- **not** a person's or a bot's own token. Hagane knows nothing of how they built what they pushed. The page still shows who pushed it (registry §7), but nothing is signed;
- **not** a manifest with a `subject`: signatures, SBOMs and attestations refer to something else. BuildKit's attestation manifests have no subject and are an index's children, so they do get provenance. That's harmless;
- an index and each of its platforms' manifests, since each is its own push. `cosign verify-attestation` on a tag checks the digest the tag names, the index for a multi-platform image.

**How a push gets one:**

1. In the push's own transaction, after `hagane_package_put`, the door calls `hagane_attest_push`, which checks that the manifest is there and was pushed with the caller's own credential. If the push counts, that function makes an `attestations` row in state `pending` with a **snapshot of the facts** (below), taken from the run, the job, the task and the credential as they are now. A run may be deleted before its image, so the facts are copied, not joined later.
2. Once the push has committed, the door builds the statement from the snapshot, signs it, uploads the bundle and its manifest to the storage registry, and records them, before it answers the client. That takes at most 10 seconds.
3. **If anything in 2 fails** (no key, OpenBao down, the storage registry refusing), the push still gets its 201. The row stays pending, and the worker `RunAttestations` (every minute in `hagane serve` and `hagane registry`) tries again, waiting one minute, then two, up to an hour between tries. A bundle that was signed before the failure is kept, so it isn't signed twice. Rows are claimed for five minutes at a time (`FOR UPDATE SKIP LOCKED`), so replicas don't sign one twice. Its `tries` and `error` show on the API.
4. A pending row whose image has since been deleted is dropped (state `dropped`).

**The facts** come only from Postgres:

| Fact | From |
|---|---|
| The repository's id, owner and name | `repos`, `orgs` at the push |
| The run's id, number, attempt, workflow path, event, ref, commit, the commit the workflow was read from, trust | `workflow_runs`, `job_tasks` |
| The job's key and name | `workflow_jobs` |
| The runner's id, name and labels | `runners` |
| Who started the run (`actor`) and on whose behalf, for an agent | `workflow_runs.actor_id`, `principals.on_behalf_of` |
| Who pushed, on whose behalf, with which credential | the request's principal and credential |
| The image, its media type and size | the push |

## 4. The SLSA v1 provenance

For a **job's push**, predicate type `https://slsa.dev/provenance/v1`:

```json
{"buildDefinition": {
   "buildType": "https://github.com/hyperspike/hagane/buildtypes/workflow/v1",
   "externalParameters": {"workflow": {"repository": "https://hagane.example/acme/widgets", "path": ".github/workflows/image.yml", "ref": "refs/heads/main"}},
   "internalParameters": {"event": "push", "repository_id": "…", "run_id": 41, "run_number": 7, "run_attempt": 1, "job": "build",
                          "trust": "trusted", "actor": {"login": "fix-bot", "kind": "agent"}, "on_behalf_of": {"login": "alice", "kind": "user"},
                          "pushed_by": {"login": "hagane-actions", "kind": "bot"}, "runner": {"id": 3, "name": "r1", "labels": ["linux"]}},
   "resolvedDependencies": [{"uri": "git+https://hagane.example/acme/widgets@refs/heads/main", "digest": {"gitCommit": "…"}}]},
 "runDetails": {
   "builder": {"id": "https://hagane.example/actions/runner"},
   "metadata": {"invocationId": "https://hagane.example/acme/widgets/actions/runs/7/attempts/1", "startedOn": "…"}}}
```

- **`builder.id`** is the install's Actions: `{HAGANE_BASE_URL}/actions/runner`. A verifier pins it to say "built by this Hagane's Actions".
- **`buildType`** names the shape of the parameters below. It's a URI under the project's own module path, a name and not a page, as GitHub's `https://actions.github.io/buildtypes/workflow/v1` is.
- **`externalParameters`** are what someone outside chose: the workflow (repository, path, ref), as on GitHub. A policy checks these: "built by `.github/workflows/release.yml` on `refs/tags/*`".
- **`internalParameters`** are Hagane's own: the event, the run, the job, the trust, who started it and for whom, who pushed, and the runner. When an agent started the run, `actor` is the agent and `on_behalf_of` the person it acts for.
- **`resolvedDependencies`** is the repository at the run's commit, and also at the workflow's commit when that's another one (a `pull_request_target`, a schedule).
- **`runDetails.metadata.invocationId`** is the run's page, so a person can go from the attestation to its log.

For an **agent's own push** (not a job's), buildType `https://github.com/hyperspike/hagane/buildtypes/push/v1` and builder `{base}/registry`. There was no build that Hagane saw. The provenance says only who pushed what, when, for whom and with which credential: `externalParameters` the image, `internalParameters` the agent, its person and the credential's id, and no dependencies. A policy that wants a build asks for the workflow buildType.

## 5. The attest API, for jobs

`POST /repos/{owner}/{repo}/attestations` (`createAttestation`), for what Hagane didn't push itself: a release's file, a binary, an image pushed somewhere else.

```json
{"subject_name": "widgets-linux-amd64", "subject_digest": "sha256:…", "predicate_type": "https://slsa.dev/provenance/v1",
 "image": "", "push_to_registry": false}
```

- **Only a job's token, while its task runs, on its own repo.** It needs `repo.attestations.write`, which only `attestations: write` in a workflow's `permissions:` grants (GitHub's key, accepted until now and granting nothing). Anyone else gets 403 `job_only`. A workflow that already said `attestations: write` starts to hold it with this, as it asked to.
- **No built-in role holds it.** The token scope `attestations:write` exists (every operation's permission needs one), but a token's permissions are what both it and its principal hold, so no person's or agent's token ever has it. The database refuses any credential but a running job's anyway (`HGJOB`). Hagane has no record of how a person built something, and signing their word with Hagane's key would make the key mean less.
- Runs that may not write (forks, untrusted) never hold it, as with every write. An agent's run holds it when its org's workflow policy names `attestations`.
- **SLSA provenance (`https://slsa.dev/provenance/v1`) is always Hagane's own**, written from the job's facts (§4) as for a push. A request that brings a `predicate` with it is a 400. So are requests for the other SLSA provenance types, so that nobody gets Hagane's signature on provenance Hagane didn't write.
- **Any other predicate type** (an absolute URI: SPDX, CycloneDX, OpenVEX, a type of your own) takes the job's `predicate`, at most 1 MiB. Hagane signs it as given. What that proves is less (§8): that a job of this run, on this runner, sent it for that digest.
- **`push_to_registry`** with `image`: the digest must be a manifest of that package in this repo, and the bundle is also stored as its referrer. Otherwise it's kept in Postgres only.
- The answer (201) is the attestation, with its bundle, signed in the request's transaction: a failure to sign is a 503 that leaves nothing behind, and the job may retry. Unlike a push, nothing else waits on it. With `push_to_registry`, the referrer is stored once the request has committed, or by the worker; until then the attestation is `pending` with its bundle.
- Audited as `attestation.created` (by the job's principal, with the run, the job, the subject, the predicate type and the key).

A workflow:

```yaml
permissions: {contents: read, attestations: write}
steps:
  - run: |
      d=$(sha256sum widgets | cut -d' ' -f1)
      curl -fsS -H "Authorization: Bearer $GITHUB_TOKEN" -H 'Content-Type: application/json' \
        "$GITHUB_API_URL/repos/$GITHUB_REPOSITORY/attestations" \
        -d "{\"subject_name\":\"widgets\",\"subject_digest\":\"sha256:$d\",\"predicate_type\":\"https://slsa.dev/provenance/v1\"}"
```

GitHub's `actions/attest-build-provenance` itself doesn't work: it asks Fulcio for a certificate, and there is none here.

## 6. Storage, listing and pages

```
attestation_keys  key_id, public_key, private_key (sealed; NULL for a file's), source, created_at, retired_at, revoked_at
attestations      id, repo_id, image, subject_name, subject_digest, predicate_type, source ('push' | 'job'), state ('pending' | 'signed' | 'dropped'),
                  facts, predicate, bundle, key_id, referrer, tries, next_at, error, task_id, created_by, created_at, signed_at
```

- Both tables have RLS and no policies; `hagane_attest_*` functions are the only way in. The worker's functions call `hagane_worker_only()`.
- **As a referrer:** the bundle is a blob, with the OCI empty config, in a manifest whose `artifactType` is the bundle's type, whose `subject` is the image, and with annotations `dev.sigstore.bundle.content: dsse-envelope` and `dev.sigstore.bundle.predicateType`, as cosign writes them. It's recorded like any referrer (`package_manifests`, pushed by nobody, which reads as Hagane). So the referrers API, `getPackageVersion`'s referrers, deletion with the image, retention, export and collection all treat it as they treat a signature someone pushed. Its few hundred bytes count towards the quota but never refuse.
- **In Postgres too**, so that an attestation for a file, or one whose referrer was deleted, can still be read.
- **API:** `GET /repos/{owner}/{repo}/attestations?subject_digest=&image=` (`listAttestations`, `repo.packages.read`) lists them, newest first, each with its bundle, its statement decoded, and **`verified`**: whether its signature checks against a key published now. A revoked key's are `false`.
- **Pages:** the image version page has an "Attestations" box: each one's predicate type, the run that made it (a link), who for, the key, and a "Verified" or "Not verified" mark. It also gives the `cosign` command to check it yourself, with the key's URL.

## 7. Verifying

```sh
curl -fsSO https://hagane.example/.well-known/hagane/attestation.pub
cosign verify-attestation --key attestation.pub --type slsaprovenance1 \
  --rekor-threshold=0 --timestamp-threshold=0 hagane.example/acme/widgets@sha256:…
```

- `--rekor-threshold=0 --timestamp-threshold=0`: there's no transparency log and no timestamp authority, and cosign 3 asks for both by default. (cosign 2 spells it `--insecure-ignore-tlog --new-bundle-format`.)
- An attestation signed before a rotation needs the key that signed it: `/.well-known/hagane/attestation-keys/<key id>.pub`, where the id is the bundle's `hint`.
- **Kyverno** (`verifyImages`, `type: https://slsa.dev/provenance/v1`, `attestors: [{entries: [{keys: {publicKeys: …, rekor: {ignoreTlog: true}, ctlog: {ignoreSCT: true}}}]}]`) and **policy-controller** (`ClusterImagePolicy` with `authorities: [{key: {data: …}, ctlog: {url: …}}]` turned off) take the same PEM. A policy then checks `predicate.buildDefinition.externalParameters.workflow` and `runDetails.builder.id`.
- With sigstore-go: a `TrustedMaterial` of the one key (`root.NewTrustedPublicKeyMaterial`), with `WithNoObserverTimestamps` (no time is attested).
- Without any of those: decode the envelope, rebuild DSSE's PAE (`"DSSEv1" SP len(type) SP type SP len(payload) SP payload`) and check the signature with the key.

## 8. What it does NOT prove

- **That the image holds what the commit says.** Runners are the customer's own machines and run the workflow's code. A runner, or a step, can push anything. Provenance proves which run **pushed** the digest, from records the runner can't change. That's SLSA Build L2's "provenance generated by the build platform", not L3's isolation.
- **For the attest API, that the job built the subject.** A job attests any digest it names, as on GitHub. The statement says that this run's job asked for it.
- **That a job-supplied predicate (an SBOM) is true.** Hagane signs it as sent.
- **Anything about a person's push**, which isn't attested at all.
- **When it was signed.** There's no trusted timestamp. A key that leaks can sign statements dated to any time, until it's revoked and verifiers drop it. Revocation reaches only verifiers that fetch the key list again; a copied PEM keeps working.
- **Freshness.** An attestation stays valid after its tag moves, and after its repo is renamed: the statement names the repo as it was then (and by id).
- **That the key is Hagane's own**, to someone who fetched it from the wrong place. Fetch it over TLS from the install's own host, or from an operator.

## 9. Audit and events

| Event | When | By |
|---|---|---|
| `attestation.signed` | A push's attestation is signed and stored, in the request or by the worker | `hagane` (system), with the subject, predicate type, key id and the push's run |
| `attestation.created` | `createAttestation` | the job, as any API call is |
| `attestation.key.rotated`, `attestation.key.revoked` | `hagane attest-key` | `hagane` (system), with the key ids |

Pushes' audit records (`package.published`) are as before. Webhooks aren't told: no forge sends an attestation event.

## 10. Where it lives

- `internal/attest`: statements, SLSA predicates, DSSE, bundles, verifying and key files, with only the standard library, so a client (`hags evidence verify`) can use it; `internal/attest/attestkey`: the keyring (database and file). Evidence's predicate is in `internal/attest/evidence.go` ([evidence](evidence.md) decision 14).
- `internal/server/attest.go`: the push's hook, signing and storing referrers, the worker, the API and the well-known keys.
- `cmd/hagane/attest.go`: `hagane attest-key generate | public | list | rotate | revoke`.
- `00300_attestations.sql`: the tables and functions; `attestations` in `permissions:` (`internal/actions/permissions.go`); `repo.attestations.write`, `attestations.keys.read` and the scope `attestations:write` in `spec/permissions.yaml`.
- The SPA: the box on `PackageVersionPage.vue`.

## 11. Slices

| | What | Done when |
|---|---|---|
| **A1** | **Built.** Keys (database, file), automatic provenance on job and agent pushes, referrers, the worker, the published keys, `hagane attest-key` | `cosign verify-attestation --key` passes on a job's image |
| **A2** | **Built.** `createAttestation` for jobs, `listAttestations`, audit | A job attests a file; one without `attestations: write` is refused |
| **A3** | **Built.** The SPA's box | The version page shows them verified |
| **A4** | Signing in OpenBao Transit | The private key never leaves OpenBao |
| **A5** | `actions/attest-build-provenance` itself, through a Fulcio-shaped endpoint of Hagane's, or keyless with a public-good Sigstore | A stock workflow's step works unchanged |
| **A6** | Logging envelopes to a Rekor, old ones included | Bundles carry log entries; no re-signing |

## 12. Checked

On 2026-12-27, with distribution v3.1.5 behind the door, in `internal/server/attest_test.go` and `internal/attest/attest_test.go`:

- A job's push, with its token from the runner protocol: the bundle fetched as a client would (the referrers API, the manifest, the blob), the key from `/.well-known/hagane/attestation.pub`, and DSSE's PAE rebuilt by hand, not with `internal/attest`. The statement names the image, the workflow, the ref, the commit, the job, the runner and the run's page.
- A forged statement under the real signature fails, both by hand and with Hagane's own verifier; so does another key's signature claiming Hagane's key id.
- A job without `attestations: write`, a person and an agent are refused `createAttestation` (403). Job-written provenance, and the old provenance type, are 400. `push_to_registry` for a digest the package hasn't got is 422.
- A job attests a file, and an SBOM of its own that's stored as the image's second referrer.
- An agent's run names the agent as `actor` and its person as `on_behalf_of`. An agent's own push gets the push buildType, naming the agent and its person.
- After a rotation, both keys are published, and the old key's attestation still verifies with the old key and not with the new one. After revocation, the API says it isn't verified, and the key isn't served.
- With the secret store failing, the push still gets its 201. The row is pending with its error; the worker signs it once the store is back, and the retry is audited.
- `HAGANE_ATTEST_KEY`'s key signs, is published beside the database's, and its private half isn't in the database.
- **`cosign verify-attestation --key`** (cosign v3.1.7, `--rekor-threshold=0 --timestamp-threshold=0`) passes against the door, and fails with another key. The first try found the signature but no match: the envelope's signature carried a `keyid`, which cosign compares with its own (§1).

**Not checked:** a real runner pushing (the tests take a job's token through the runner protocol by hand), Kyverno and policy-controller, sigstore-go's verifier itself, OpenBao Transit sealing of the key (the tests use the key-file sealer), and S3 behind distribution.

## Decided (Dan, 2026-12-27)

1. Hagane's own key, not keyless; no Fulcio or Rekor of our own.
2. Provenance from Hagane's records, so the runner can't forge it; stored as a Sigstore bundle referrer.
3. Jobs may ask for attestations of other artifacts.
4. Verification with `cosign verify-attestation --key`, Kyverno or policy-controller; the key at a well-known URL and through the CLI.
5. Keyless-compatible format, so Fulcio and Rekor can come later without signing again.

**Open:** whether `buildType` should be under a domain the project registers rather than its module path; and whether Hagane should ever attest a person's push (a different buildType, "pushed by", no build).
