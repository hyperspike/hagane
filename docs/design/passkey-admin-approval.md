# Passkeys as a second factor for admins (design, 2026-12-28)

Roadmap, Enterprise and identity: "2nd factor admin approval with passkeys" (Dan's words). Branch `ent-passkeys`, migrations 00540–00549.

Sign-in is the enterprise IdP's (OIDC or SAML), and Hagane keeps no passwords. Today a stolen admin session, or an IdP that is itself compromised, is every power that admin holds. This adds a factor the IdP doesn't control: WebAuthn passkeys registered in Hagane, asked for on the operations that change who may sign in, what is recorded, and what can be lost. Optionally, the riskiest of those also need a second admin's passkey.

How I read the one line:
- **"2nd factor"**: a passkey assertion on top of the IdP session, per sensitive operation, not at sign-in. Hagane doesn't sign anyone in with a passkey (that's the separate roadmap row "Local accounts with passkeys, for installs without an IdP").
- **"admin"**: the people whose powers the gated operations need: enterprise owners and org owners. Hagane has no instance admins (maintenance-and-upgrades.md §8): the operator's powers are the CLI's, as the schema owner, and stay outside this.
- **"approval"**: both meanings. The person approves their own risky request with their passkey; and, where the enterprise turns on the two-person rule, a second admin approves it with theirs.

Status: on main a89c9856 (migration 00540). Tried with a software authenticator in Go tests (the real go-webauthn verifier on both ends of the ceremony) and in headless Chromium's virtual authenticator (over CDP) against `hagane serve -fixture`: registering a first and a second passkey through the dialog, and saving the enterprise's policy with one, then cancelling. The two-person approval was tried only in Go tests. Not tried with a hardware key or a platform authenticator.

## 1. Passkeys

- **Who registers them:** anyone signed in, in a browser session, at Settings → Passkeys. The enterprise policy (§4) *requires* them of admins, but anyone may add one, and then their own gated operations ask for it.
- **Several per person**, at most 10, each with a name (1–64 characters, "Passkey" by default), when it was added, when it was last used, and whether it is synced (the backup-eligible flag). Renaming needs nothing more; adding and removing do (below).
- **The ceremony** is WebAuthn Level 3 through `github.com/go-webauthn/webauthn` (v0.18.2):
  - relying party ID: the host of Hagane's base URL; origin: the base URL's origin. No related origins, no iframes.
  - registration: `attestation: none` (no attestation is kept: Hagane trusts the person's session, not a vendor's certificate chain), `residentKey: preferred`, `userVerification: required`, ES256, EdDSA and RS256, and the person's existing passkeys in `excludeCredentials`. The user handle is the person's principal id (16 bytes, no personal data).
  - assertion: `userVerification: required`, `allowCredentials` the person's passkeys, a 32-byte random challenge, a 2-minute timeout.
  - Hagane refuses an assertion without the UV flag, from another origin or RP ID, with a sign count that went backwards (the clone warning), or for a credential that isn't the person's.
- **Adding a second passkey needs the first** (§2: `createUserPasskey` is gated), so a stolen session can't add its own. The first needs only the session.
- **Removing one needs a passkey check, or a fresh sign-in** (`or-step-up`, §2): you can remove a lost passkey with a sign-in at the IdP in the last 15 minutes. You can't remove your last passkey yourself while the enterprise requires passkeys and you are an admin; another admin resets you (§5).
- **You're told** of every passkey added, removed or reset, by email and in your security notices (reason `passkey`, in `GET /user/security`).

Stored: `passkeys` (00540), one row per credential, with the credential id (unique), the go-webauthn credential record (public key, flags, sign count, transports, AAGUID) as JSON, name, `created_at`, `last_used_at`. Row-level security: your own rows only; admins read others' through functions that check `enterprise.passkeys.read`.

## 2. Passkey checks on sensitive operations

### Marking an operation

The spec marks an operation `x-passkey`, carried by specgen into `specmeta.Operation.Passkey`:
- `required`: a session must answer a passkey check bound to this request;
- `two-person`: the same, and when the enterprise has the two-person rule on (§3), a second admin must approve it too;
- `or-step-up`: a passkey check, or else a fresh sign-in at the IdP (only `deleteUserPasskey`).

specgen allows `x-passkey` only on writes (audited operations). A handler can ask for a check itself, for an operation that is sensitive only sometimes: `s.requirePasskey(ctx, mode)` (used by `setOrgMember` when it gives the owner role).

**How a new operation opts in** (for ent-admin, ent-audit, ent-kms, ent-quotas and later branches): add `x-passkey: required` (or `two-person`) to the operation in `spec/paths/…`, run `GOWORK=off make generate`, add it to the list in §6 below and to `TestPasskeyGatedOperations`' expected list (it fails until you do, so the list stays reviewed), and test that a session without a check gets `403 passkey_required`. Nothing else: the gate, the SPA dialog and the audit detail come with the mark. An operation that is sensitive only for some bodies calls `s.requirePasskey(ctx, "required")` from its handler, before it writes anything.

### The flow

1. A session calls a gated operation without a `Passkey-Check` header. The gate (in `authorize`, after the permission check, so nobody can probe what they couldn't do) answers **403 `passkey_required`**, whose problem carries `passkey`:
   - `check_id`: a new passkey check, written in its own short transaction so the 403 doesn't roll it back;
   - `options`: the WebAuthn request options (`{"publicKey": {...}}`) to pass to `navigator.credentials.get`;
   - or, for a person with no passkey who needs one (§4), `enrol: "/settings/passkeys"` and no check.
2. The SPA's openapi-fetch middleware shows a dialog, "Confirm with your passkey", naming the operation. Its button runs `navigator.credentials.get` and posts the answer to **`POST /user/passkey-checks/{check_id}`**. A failed answer is audited (`passkey.check.failed`, with the reason) and the check stays open until it expires.
3. The middleware repeats the original request, byte for byte, with `Passkey-Check: <check_id>`. The gate takes the check once (in the request's transaction, so a request that fails later leaves it unused) and the operation runs. Its audit record carries `detail.passkey: {check, passkey}` (and, for two-person, `approval_id` and `approved_by`).

### What binds a check

- **To the request:** the operation, its path and query, and its body, by the same digest agents' approvals use (`requestDigest`). A check for releasing one legal hold can't release another, or change an IdP.
- **To the session:** the check belongs to the credential that was refused; another session, or a token, can't use it.
- **To a challenge:** each check has its own 32-byte challenge, stored with the go-webauthn session data, answered once.
- **Short-lived:** the challenge must be answered within 5 minutes, and the answered check used within 5 minutes of the answer. A check is used once.

### Tokens

Passkeys need a browser. When the enterprise requires passkeys (§4), a token (a person's, a bot's, an agent's, a job's) is refused every gated operation with `403 passkey_required` and no check: "do this in the browser". When it doesn't, tokens aren't asked (a person's passkey protects that person's sessions; their tokens are their own risk, and creating one is a step-up operation on sec-stepup).

### Service accounts

Dan, 2026-12-29: one exception to the paragraph above. A **service account** is an enterprise's own bot (a principal of kind `bot` with no org, in that enterprise), such as forge-operator's (`hagane operator-token`). Where an operation says `x-passkey-service: allow` (generated into specmeta as `PasskeyService`, beside `Passkey`), a service account's token may make it while the enterprise requires passkeys, and its two-person check with it: a bot has no passkey to answer a check with, and nobody to ask for a second one. The gate (`passkeyGate`, `passkeyServiceExempt`) lets it through only then; the audit record names the bot as the actor and says `passkey_exempt: "service_account"`.

- `inviteLocalAccount` opts in, and only for invitations that don't make an owner (`passkeyServicePerson`): an owner invitation makes someone who may sign in past the IdP and do anything, so it still needs a person with a passkey, as `resetLocalAccount` and every other gated operation do.
- Later opt-ins: the audit lake's and streams' settings (audit-iceberg-and-shred.md), and `createTrustDomain` and `updateTrustDomain` (Dan, 2026-12-30), for forge-operator's `spec.spiffe`. A service account that trusts a domain whose keys it holds can authenticate as any bot it may bind to an ID there; binding needs `enterprise.bots.write` or `org.bots.write`, which an enterprise owner has without a passkey anyway.
- Not a person's token, an agent's, a job's, or an org's bot, even one made an enterprise owner.
- With the policy off, tokens aren't asked anyway, so the exception changes nothing then.
- specgen allows `x-passkey-service` only on `x-passkey` enterprise operations.

## 3. The two-person rule

An enterprise can turn on `two_person` in its passkey policy; it needs `mode: required`. Then each `two-person` operation needs, besides the requester's own check, a second admin's approval:

1. The requester answers their check as in §2. Instead of becoming usable, the check becomes **pending**, for 1 hour. The SPA's dialog says so ("Waiting for a second admin") and polls `GET /user/passkey-checks/{check_id}`.
2. The people who could make the request themselves (who hold the operation's permission on its resource, an org's or the enterprise's) are told: a security notice, and an email. `GET /user/passkey-approvals` lists the pending requests they may decide: who asked, the operation, its path, and its body with secrets masked (`secret`, `password`, `private` and `token` in a field's name).
3. One of them approves with **`POST /user/passkey-approvals/{check_id}/approve`**, which is itself `x-passkey: required` (their own check, bound to this approval; a person with no passkey can't approve, grace or not), or rejects (`…/reject`, no passkey needed, with a reason). The requester can't decide their own. Both are audited (`passkey.approval.approved`, `passkey.approval.rejected`), naming the request.
4. Once approved, the requester's dialog repeats the request with the same `Passkey-Check`, within 15 minutes. Its audit record names the approver (`approved_by`).

A pending request that nobody decides in an hour expires. The approver must still hold the permission when they approve; the requester must still hold it when they repeat the request (authorize runs again).

## 4. Enterprise policy

`GET/PATCH /enterprises/{e}/passkey-policy` (`enterprise.passkeys.read`/`write`, owners):
- `mode`: `off` (the default) or `required`.
  - `off`: nobody must have a passkey. People who have one are asked for it on gated operations, in their sessions.
  - `required`: admins (enterprise owners and org owners) must have one. Gated operations are refused to tokens (§2).
- `grace_days`: 0–90, default 14, counted from when `mode` became `required` (`required_since`). Within the grace, a gated operation from someone with no passkey goes through, and the SPA shows a banner saying by when to add one. After it, they're refused gated operations with `passkey_required` and `enrol` until they add one; everything else works as before, and sign-in is untouched.
- `two_person`: §3.
- `enrol_by`: the end of the grace (read-only).

Turning the policy off, shortening the grace or turning off the two-person rule is the policy's own `x-passkey: two-person` operation, so with the rule on it needs a second admin.

`GET /enterprises/{e}/passkey-enrolment` lists the enterprise's admins and how many passkeys each has, and when one was last used: who the policy would refuse.

## 5. Recovery

- **You lost one of several:** remove it with another (or with a fresh sign-in).
- **You lost all of them:** an enterprise owner with a passkey resets you: `DELETE /enterprises/{e}/members/{login}/passkeys` (`enterprise.passkeys.write`, `x-passkey: required`, and the handler insists the owner actually answered a check). It removes all your passkeys, audits `passkey.reset` with the count and who, and tells you (security notice and email: "an owner reset your passkeys; if you didn't ask for this, tell your security team"). You then add a new one with just your session. You can't reset yourself this way. `GET /enterprises/{e}/members/{login}/passkeys` shows an owner your passkeys' names and dates, never their keys.
- **The only owner lost theirs:** the operator, as the schema owner, `hagane passkeys reset <enterprise> <login>`, which audits and tells the same (actor `hagane`).

## 6. The gated operations

`two-person` (the riskiest: who may sign in, what is recorded, what can be lost):
- `createEnterpriseIdentityProvider`, `updateEnterpriseIdentityProvider`, `setOrgSso`
- `updateAuditSettings`, `deleteAuditStream`, `updateRetention`
- `releaseLegalHold`
- `deleteOrganization`
- `updatePasskeyPolicy`

`required`:
- sign-in and access policy: `setEnterpriseIPAllowlist`, `setOrgIPAllowlist`, `setEnterpriseTokenPolicy`, `setOrgTokenPolicy`, `rotateEnterpriseIdpSamlKey`
- new ways to authenticate: `createTrustDomain`, `updateTrustDomain`, `createAgentIssuer`, `addEnterpriseSSHCertificateAuthority`, `createEnterpriseBotToken`; and the enterprise's OAuth apps, which sign people in, trusted ones without asking them: `createEnterpriseOAuthApp`, `updateEnterpriseOAuthApp`, `regenerateEnterpriseOAuthAppSecret` (all `x-passkey-service: allow`, for forge-operator)
- the record: `createAuditStream`, `updateAuditStream`, `updateSignalSettings`
- roles: `createRole`, `updateRole`, `deleteRole`; and `setOrgMember` when it gives the owner role (handler check)
- lifting a freeze: `unfreezeEnterpriseMember`, `unfreezeEnterpriseMemberCredential`, `unfreezeOrgMember`, `unfreezeOrgMemberCredential`
- `startEmergencyOverride` (not two-person: an override is for the night nobody else is awake)
- passkeys themselves: `createUserPasskey` (a second one), `approvePasskeyApproval`, `resetMemberPasskeys`

`or-step-up`: `deleteUserPasskey`.

From the other ent branches, combined on `ent-all`, as each design lists them:
- `two-person`: `shredAuditSubject` (ent-audit), `deleteTenantKey` (ent-kms).
- `required`: `startImpersonation`, `blockOrgPerson` (ent-admin); `updateAuditLake`, `deleteAuditLake` (ent-audit); `setTenantKey`, `rotateTenantKey` (ent-kms); `setEnterpriseStorage`, `setOrgStorageQuota`, `deleteOrgStorageQuota` (ent-quotas); and, as a handler check, `decideEnterpriseAbuseReport` and `decideRepoAbuseReport` when the action is `suspend` or `block` (ent-admin).
- ent-audit's `createAuditStream`, `updateAuditStream`, `deleteAuditStream` and `updateAuditSettings` were already gated above.

Local accounts (docs/design/local-accounts.md): `two-person` `updateLocalAccountPolicy` (both settings, `local_accounts` and LA2's `local_credentials`), `resetLocalAccount`, (LA3, since it may now make a break-glass owner) `inviteLocalAccount`, and (LA5) `enableLocalAccount` (each gives sign-in back); `required` LA5's `disableLocalAccount` and `deleteLocalAccount`, and LA2's own-credential writes `setLocalPassword`, `confirmLocalTotp`, `createLocalRecoveryCodes` and `deleteLocalPassword` (also `x-step-up`; asked of a local account only when it has a passkey, so one that signs in with a password alone answers with its fresh sign-in). `revokeLocalInvitation` isn't gated: it only takes a link away.

Of those, `startImpersonation`, `shredAuditSubject`, `updateAuditLake`, `deleteAuditLake`, `setTenantKey` and `deleteTenantKey` are `x-step-up: true` as well, by sec-stepup's measure (new credentials, losing things, the record); `rotateTenantKey`, the storage limits and the moderation operations aren't.

## 7. Composing with step-up at the IdP (sec-stepup)

`sec-stepup` (on main; docs/design/step-up-ssf-dbsc.md) adds `x-step-up: true`, `specmeta.Operation.StepUp`, `s.requireStepUp`, `403 step_up_required` with `sign_in`, and an SPA dialog. The two sit side by side:

- **Shapes match.** Both are spec extensions carried by specgen to a field of `specmeta.Operation`, checked in `authorize` after the permission check, with a handler-level helper, answering a 403 problem with a stable code and a field saying what to do (`sign_in`, `passkey`). Many operations carry both marks (the IdP, audit and freeze operations).
- **An operation may need both.** Order in `authorize`: frozen, permission, step-up, passkey. A request that needs both first gets `step_up_required`, signs in again, and is then asked for the passkey.
- **A passkey check counts as a step-up** for the one request it's bound to: phishing-resistant, user-verified and fresh is at least what a re-sign-in proves. It doesn't clear a session *marked* for step-up (by a rule or a shared signal): that is the IdP's to clear.
- **A fresh step-up counts as a passkey check** only on `or-step-up` operations.

Done on `ent-all`, where both are combined:
1. `cmd/specgen/main.go` keeps both fields of `op` and `specmeta.Operation` (`StepUp bool`, `Passkey string`), and both in the generated line.
2. `internal/server/authz.go`, after the tenant-key lock and the org block: `withPasskeyRequest`, then `s.passkeyPeek(ctx, pr)`, which checks the `Passkey-Check` header (this session's check, for this operation and request digest, answered or approved, unexpired) without taking it; then `s.stepUp(ctx, meta, operationID, pk)`, which skips the *risky* condition when `pk` but still refuses a *marked* session; then `s.passkeyGate(...)`, which takes the check in the request's transaction.
3. `freshSignIn` and its query (`MySessionCreated`) are gone: `or-step-up` passes for a session that signed in within the enterprise's `StepUpMaxAge` (`Credential.AuthenticatedAt`) and isn't marked. Its 403 `passkey_required` also carries `sign_in` (`/login/{idp}/step-up`) for a session with an IdP, and `PasskeyDialog.vue` offers "Sign in again instead" beside the passkey. As `deleteUserPasskey` is `x-step-up` too, a session past the max age is asked to step up first, so in practice the `sign_in` shows only for operations marked `or-step-up` without `x-step-up` (none today).
4. `deleteUserPasskey` and `createUserPasskey` are `x-step-up: true`. Adding a first passkey needs a fresh sign-in; adding another, or removing one, is satisfied by a passkey check too.
5. `spec/components/problem.yaml` keeps both `sign_in` (its description now names `passkey_required`) and `passkey`.
6. The SPA: both are openapi-fetch middlewares on `api`, and each acts on its own code only, so they compose as they are. sec-stepup's (`web/src/lib/stepupState.ts`, registered when main.ts imports it) shows `StepUpDialog.vue`, which sends the person to sign in again; this one (`web/src/lib/reauth.ts`, `api.use(reauth)` in main.ts) shows `PasskeyDialog.vue` and repeats the write. openapi-fetch runs `onResponse` last-registered first, so reauth's repeated answer is what stepupState then sees: a repeat refused `step_up_required` still gets its dialog. Both lines stay in main.ts; `failure()` (lib/mutate.ts) has only sec-stepup's. The dialogs stay two.
7. Op lists: sec-stepup marks many of §6's operations; that's intended. The other ent branches' operations are gated as §6 lists.
8. Migrations don't overlap (00364–00366 there, 00540–00549 here), and neither touches the other's functions.

## Decisions taken

For Dan to review:
1. **"Admin" is enterprise owners and org owners.** Hagane has no instance admins; the operator's CLI isn't gated.
2. **The factor is per operation, not per sign-in,** and bound to the exact request (digest), the session, and a fresh challenge, for 5 minutes, once.
3. **Policy is off by default.** Turned on (`required`), admins must enrol within a grace (14 days by default); without a passkey after it, only gated operations are refused. Sign-in is never blocked.
4. **People who add a passkey voluntarily are asked for it** on gated operations even when the policy is off.
5. **Tokens are refused gated operations when passkeys are required,** including bots' and agents' tokens: these operations become browser-only. When the policy is off, tokens aren't asked. The one exception (Dan, 2026-12-29) is a service account's token on an operation marked `x-passkey-service: allow`, such as `inviteLocalAccount` for invitations that don't make an owner (§2, Service accounts, lists them).
6. **The two-person rule is per enterprise, for a fixed set of operations** marked in the spec (`x-passkey: two-person`), not configurable per operation. It needs `mode: required`. A pending request lasts 1 hour; an approval, 15 minutes. The approver must hold the same permission and answer their own passkey check. Emergency overrides aren't two-person.
7. **Adding a second passkey needs the first; removing one needs a passkey or a fresh sign-in;** you can't remove your last while it's required of you.
8. **Recovery is by an enterprise owner with a passkey,** never yourself, and you are told by email and in your security notices (`GET /user/security`; the SPA's security page doesn't list notices yet, for any reason). The only owner is reset by the operator's CLI.
9. **No attestation**, so any authenticator (synced passkeys, security keys, platform ones) is accepted; an enterprise that wants only hardware keys would need an AAGUID allowlist, not built.
10. **Approvers see the request's body with secrets masked** by field name.
11. **One header, `Passkey-Check`, for both** a person's own check and an approved two-person request: the approval is a state of the requester's check.
12. **Failures are audited** (`passkey.check.failed`); challenges and checks that are never answered aren't.

## Not built

- An AAGUID allowlist (hardware keys only) and attestation.
- Signing in with a passkey (the separate roadmap row).
- Passkeys in exports: they're the person's, kept with credentials, and an org export doesn't carry credentials.
- Two-person for org owners' own org settings beyond the listed operations.
