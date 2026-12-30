# Step-up, Shared Signals and device-bound sessions (design, 2026-12-28)

The last open items of [security signals](security-signals.md) (§7, slice 7, and §5.2's `step_up` response): roadmap "Step-up at the IdP for risky actions; OpenID Shared Signals (SSF); device-bound sessions (DBSC)". Three slices, in this order.

Status: landed 2026-12-28, migrations 00364–00366; the SSF transmitter (§2, Transmitting) 2026-12-29, migration 00624; its risk levels per person (00692) and ES384 (00693) after the interop trial; and Dan's three follow-ups to it (opt-in email subjects, an owner's status sticking, receivers' tokens in the leaked-token scan) 2026-12-29, migration 00690. DBSC tried in Chrome 159 on 2026-12-29 (§3). SSF transmitter tried against caep.dev's and quarkus-openid-ssf's receivers on 2026-12-29 (§2, Interop trial). Not tried against a real IdP or another vendor's SSF transmitter: the tests use the in-test OIDC provider (`login/idptest`), crewjam's IdP, a fake SSF transmitter, Hagane's own receiver and a software DBSC key.

## 1. Step-up at the IdP

### What needs it

- **Risky operations** say so in the spec: `x-step-up: true`, carried to `specmeta.Operation.StepUp`. specgen allows it only on writes. Marked:
  - new credentials: `createUserToken`, `addSSHKey`, `addSigningKey`, `addDeployKey`, `createBotToken`, `createAgentToken`, `createEnterpriseBotToken`;
  - losing things: `deleteRepository`, `transferRepository`, `deleteOrganization`;
  - who may sign in, and from where: `createEnterpriseIdentityProvider`, `updateEnterpriseIdentityProvider`, `setOrgSso`, `setEnterpriseIPAllowlist`, `setOrgIPAllowlist`, `setEnterpriseTokenPolicy`, `setOrgTokenPolicy`, `updateSessionSettings`, and the SSF receiver's `setIdentityProviderSsf` and `deleteIdentityProviderSsf`;
  - the record: `createAuditStream`, `deleteAuditStream`, `updateAuditSettings`, `releaseLegalHold`;
  - lifting a freeze: the four `unfreeze*` operations;
  - `startEmergencyOverride`.
  - sending data out, and widening what people may do (Dan, 2026-12-29): `createRepoWebhook`, `createOrgWebhook`, `createRepoMirror` (a push mirror copies the whole repository out), and `updateRole` (everyone holding the role gains what it gains).
  - And changes inside an operation, which the handler checks itself (`s.requireStepUp`): `updateRepository` making a repo public (security-signals.md §4.3's `create-then-publicise` names it), and `updateRepoWebhook`/`updateOrgWebhook` pointing a hook at a new URL or turning on its confidential events. Pausing a hook, or changing its events or format, is everyday.
- **Risky sessions.** A session, or a person, can be marked as needing a fresh sign-in (`step_up_after`):
  - by a rule whose response is `step_up` (the detector), on the finding's session, or on its person when the finding's credential isn't a session;
  - by the SSF receiver (slice 2): credential changed, assurance lowered.
  - A marked session needs step-up before **every write**, not only the risky ones; its reads go on, so the person can still see their security page and why.
  - A person's mark applies to each of their sessions until that session steps up, and to their tokens (and their agents') until they step up in any session.

### What "recent and strong" is

- A session keeps `authenticated_at`: when the IdP last authenticated the person for it. A sign-in sets it to the ID token's `auth_time` or the assertion's `AuthnInstant` (never later than the session's start), and a step-up to the new one. Before 00364 it is the session's `created_at`.
- **Recent:** within the enterprise's `step_up_max_age`, 15 minutes by default (1 minute to 24 hours), set in the enterprise's session settings (`GET/PATCH /enterprises/{e}/session-settings`).
- **Strong:** the provider's required authentication context, as sign-in already enforces it (`required_acr`: `acr_values` for OIDC, `RequestedAuthnContext` for SAML). A step-up asks for it again and refuses an answer without it.

### The flow

1. The API answers **403 `step_up_required`**, with `sign_in` set to `/login/{idp}/step-up` (the session's own provider) and a detail saying why (the operation is risky, or the session was marked). For a token, the problem has no `sign_in`: its person signs in again in the browser. A token's refusal also carries RFC 9470's `WWW-Authenticate: Bearer error="insufficient_user_authentication"`.
2. The SPA (an openapi-fetch middleware) shows a dialog, "Sign in again to continue", whose button goes to `sign_in?return_to=<this page>`. A page that failed to load shows the same in its error box.
3. `GET /login/{idp}/step-up` needs the browser's session, of that provider. It begins a sign-in tied to the session (`login_states.step_up_credential`) and sends the person to the IdP:
   - OIDC: `prompt=login`, `max_age=0`, and `acr_values` when the provider requires one;
   - SAML: `ForceAuthn="true"`, and the `RequestedAuthnContext` when it requires one.
   - Without a session of that provider, it is an ordinary sign-in.
4. The answer must say the person authenticated during this sign-in (OIDC `auth_time`, SAML `AuthnInstant`, no earlier than a minute before it began), meet the required ACR, and be the session's own person (the subject linked to its principal). Then the session's `authenticated_at`, `amr` and `acr` are updated, the session keeps its cookie, `auth.step_up` is audited, and the browser goes back to `return_to`. Anything else is `auth.step_up.failed`, with the reason, and the session is as it was.

Each change to a credential or principal row notifies `hagane_auth`, so the auth cache drops the old answer at once.

## 2. OpenID Shared Signals: receiving and transmitting CAEP and RISC

### Configuration

An enterprise's IdP is the transmitter; Hagane is a receiver, per identity provider:
- `GET/PUT/DELETE /enterprises/{e}/identity-providers/{idp}/ssf`: the transmitter's `issuer`, its `jwks_uri` (when empty, read from `{issuer}/.well-known/ssf-configuration`), and the `audience` its SETs must name (Hagane's push URL by default).
- The answer gives `push_url`, the endpoint to give the transmitter as the stream's `endpoint_url` (delivery `urn:ietf:rfc:8935`), and when the last event and the last verification arrived.
- The stream itself is made at the transmitter, by its admin: Hagane doesn't call the transmitter's stream management API.

### Receiving

`POST /ssf/{idp}/events` (outside the API, like `/login` and `/scim`), RFC 8935 push:
- The body is one SET (`Content-Type: application/secevent+jwt`), a JWS with `typ: secevent+jwt`, signed with a key in the transmitter's JWKS (RS256, ES256, PS256 and their larger kin; never `none` or HMAC).
- RFC 8417 and SSF 1.0 §4: `iss` is the configured issuer, `aud` includes the audience, `iat` is no more than 5 minutes ahead and no older than 7 days, `jti` is present and new (kept 7 days, per provider), no `exp`, no `sub`, exactly one event.
- The subject is the top-level `sub_id`, or else the event's `subject` (CAEP and RISC's older form). Formats: `iss_sub` (the provider's own issuer, or the SSF issuer, and the person's subject at the provider), `email` (a linked person whose verified email that is), `opaque` (the subject itself), and `complex` with a `user` of one of those.
- 202 when taken, including events it doesn't act on and subjects it doesn't know; 400 with RFC 8935's `{"err", "description"}` (`invalid_request`, `invalid_key`, `invalid_issuer`, `invalid_audience`) otherwise. A replayed `jti` is 202 and does nothing.

What each event does to the person (a principal linked to the provider):

| Event | Action |
|---|---|
| CAEP `session-revoked`, RISC `sessions-revoked` | revoke their sessions from this provider |
| CAEP `credential-change` | mark the person for step-up (§1) |
| CAEP `assurance-level-change`, `change_direction: decrease` | mark the person for step-up |
| CAEP `assurance-level-change`, increase or none | nothing |
| RISC `credential-compromise` | revoke their sessions, and mark them for step-up |
| RISC `account-disabled` | revoke their sessions and (unless the receiver's `revoke_tokens` is off) their API tokens, and freeze the person (§5.2's frozen state, reversible, `frozen_reason` naming the IdP) |
| RISC `account-purged` | the same as disabled |
| RISC `account-enabled` | nothing (a freeze is lifted by a person) |
| SSF `verification` | record that the stream works |
| anything else | nothing |

Every event that names a known person is audited as `ssf.event.received` (actor `hagane`, resource `idp:<id>`) with the event type, `jti`, subject format and what was done. Unknown subjects and ignored events are counted (`hagane_ssf_events_total{event,outcome}`), not audited.

### Transmitting (2026-12-29, 00624)

Hagane is also a transmitter of its own CAEP and RISC events, to receivers an enterprise's owner lets have them (a SIEM, another IdP, another app that wants to end a session when Hagane freezes someone). Built in `internal/ssf` (`transmit.go`, `events.go`, `deliver.go`); migration 00624.

**Receivers and owners.** An owner (new permissions `enterprise.ssf.read` and `enterprise.ssf.write`, in the owner role and the `enterprise:security` scope) makes a *receiver*: a name, an optional `audience`, and a bearer token (`hgssf_` and 43 base64url characters), shown once and kept as a SHA-256. Owners' API (the SPA's "Shared Signals receivers" box on the enterprise security page, behaviour tab, next to the findings):
- `GET/POST /enterprises/{e}/ssf/receivers`, `DELETE …/ssf/receivers/{receiver_id}` (its streams and queues go with it);
- `POST …/ssf/receivers/{receiver_id}/streams`: a push stream for a receiver that doesn't speak the stream management API (endpoint URL, optional `Authorization` header, sealed like an audit stream's secret);
- `PATCH/DELETE …/ssf/streams/{stream_id}`: enable, pause, disable (`status`, `reason`), turn `include_email` on or off, remove;
- `POST …/ssf/receivers/{receiver_id}/token`: a new token, shown once; the old one stops working, and a revoked one is replaced (the receiver keeps its streams).
Every write is `x-step-up` and audited (`ssf.receiver.*`, `ssf.stream.*`); the two creates and the new token are `x-passkey: required`.

**Email is opt-in per stream** (Dan, 2026-12-29). By default a SET names its person only by `iss_sub`: Hagane's issuer and their id, which tells a receiver nothing about them it didn't know. An owner can turn `include_email` on for a stream (when making a push stream, or by `PATCH`), and then `sub_id` is `aliases` of the `iss_sub` and their address, for receivers that match people by email. The SPA says what that discloses: the receiver learns the address of everyone an event is about. A receiver can't turn it on: the stream management API takes no such field (an `include_email` in its body is ignored, as any unknown field is). It applies to SETs made from then on; those already queued keep the subject they were made with.

**An owner's pause or disable sticks** (Dan, 2026-12-29). A stream keeps who set its status (`status_by`: `receiver` or `owner`, and which owner). A receiver may pause, disable, resume or re-enable its own changes, but `POST /ssf/status` on a stream an owner paused or disabled is 403, whatever status it asks for (SSF 1.0 §8.1.2.2: "the Event Receiver is not allowed to update the stream status"), checked again in the `UPDATE` so a race with the owner can't slip through. Only an owner lifts it; once an owner enables it, the receiver can pause it again. The SPA shows who set a stream's status, and that the receiver can't change an owner's. A receiver can still update, replace or delete its stream while it's held: deleting stops delivery too, which is no more than the receiver could do by ignoring it.

**A receiver's token is a Hagane token in the push scan** (Dan, 2026-12-29). `hgssf_` joins `internal/secretscan`'s prefixes: 43 base64url characters (256 random bits), the same shape as `hguser_` and `hgscim_`, and like them with no checksum, nor a need for one: the prefix, the exact length and the word boundaries make a chance match rare, and a match that isn't a live token's hash costs one lookup and is let through. `hagane_live_token_count` counts receivers' tokens not revoked, so the policy hook refuses a push carrying one with no bypass, and its message says where an owner replaces it. A receiver's token isn't a credential that freezes (it belongs to no principal), so leaked-token-push has a second limit, by `leaked_ssf_receiver_id`, and its enforcing response to such a hit is to **revoke the token** (`token_revoked_at`, finding response `revoked_ssf_token`, audited `ssf.receiver.token.revoked` by the detector) rather than freeze the pusher or disable the receiver. Revoking was chosen over disabling because the leak is of the token, not of the streams: the receiver's push streams keep delivering to their endpoints, so the security events it relies on don't stop, while whoever found the token can't read the streams, repoint them, pause them or poll them. A polled stream's SETs wait (at most 7 days) until an owner issues a new token. In notify mode the push is still refused and the finding raised; the token stays live. Only the receiver's own enterprise's push revokes it.

**Transmitter metadata.** `GET /.well-known/ssf-configuration` (SSF 1.0 §7.1): `spec_version 1_0`, `issuer` (Hagane's base URL), `jwks_uri` (`/ssf/jwks.json`), both delivery methods, the configuration, status, add/remove-subject and verification endpoints, `authorization_schemes` RFC 6750, `default_subjects: ALL`.

**Stream management API** (SSF 1.0 §8), outside `/api` like `/scim`, the receiver's bearer token on every call (401 and `WWW-Authenticate` without a valid one; another receiver's stream is 404):

| Endpoint | Does |
|---|---|
| `GET /ssf/stream[?stream_id=]` | one stream's configuration, or the receiver's every stream |
| `POST /ssf/stream` | create (`delivery`, `events_requested`, `description`); 409 past 5 streams a receiver |
| `PATCH /ssf/stream`, `PUT /ssf/stream` | update (partial), replace |
| `DELETE /ssf/stream?stream_id=` | delete |
| `GET/POST /ssf/status` | `enabled`, `paused` (held, at most 7 days), `disabled` (dropped, and nothing held); 403 for a status an owner paused or disabled |
| `POST /ssf/subjects:add`, `:remove` | subjects are ALL by default; remove leaves a person out, add puts them back. Subjects: `iss_sub` (Hagane's issuer, the person's id), `email`, `aliases`. An unknown subject is taken all the same (200/204), so the answer says nothing of who is in the enterprise |
| `POST /ssf/verify` | queues a verification SET with the receiver's `state`; at most every 10 s (`min_verification_interval`, else 429) |
| `POST /ssf/streams/{id}/poll` | RFC 8936 poll: `ack` and `setErrs` take SETs off the queue, `maxEvents` (≤ 100) the next, `moreAvailable`; it answers at once (no long polling) |

The configuration Hagane answers: `iss`, `aud` (the receiver's `audience`, else the push endpoint, else the stream's own URL), `events_supported`, `events_requested`, `events_delivered` (their intersection), `delivery` (never the authorization header), `min_verification_interval`, `description`. The receiver's changes are audited with the receiver as the actor (actor kind `ssf`).

**Keys.** SETs are ES256, or ES384 for a receiver its owner set to it (00693: for receivers leaving P-256, as quarkus-openid-ssf warns, below). They are signed with keys of their own: `signing_keys` purposes `ssf` and `ssf-es384` in development, OpenBao Transit's `HAGANE_BAO_SSF_KEY` (ecdsa-p256, default `hagane-ssf`) and `HAGANE_BAO_SSF_ES384_KEY` (ecdsa-p384, default `hagane-ssf-es384`) in production. The ES384 key is made the first time it's needed, not at start (Dan, 2026-12-29), so a deployment whose OpenBao policy doesn't cover `hagane-ssf-es384` starts as before: an owner choosing ES384 makes it first, and gets 503 `signing_key_unavailable`, naming the policy, if it can't be made; the receiver isn't changed. `/ssf/jwks.json` publishes the ES256 keys, and the ES384 ones once a receiver uses ES384 (making the key if this replica hasn't yet), each JWK with its `alg`; `hagane rotate-signing-key ssf` rotates both once a receiver uses ES384, else only ES256's. A receiver's `signing_alg` (ES256 unless the owner chooses ES384 when making it, or later with `PATCH /enterprises/{e}/ssf/receivers/{id}`) applies to every stream of the receiver's, from the next SET queued. SSF has no metadata for the algorithm, but allows other claims, so `/.well-known/ssf-configuration` also says `signing_alg_values_supported: ["ES256", "ES384"]`. The algorithm is the receiver's, not the stream's, because SSF's stream configuration has no field for it and the receiver's software can't ask for one; keeping it there also leaves stream configuration alone. The issuer's own key (`/.well-known/jwks.json`, which gitdb trusts) isn't used: a SET has no `exp`, and a verifier that doesn't insist on one shouldn't be handed a Hagane-signed JWT it might take for a token. `issuer.SignSET` signs one: `typ: secevent+jwt`, the claims as given.

**What is sent.** Each stream reads its enterprise's audit log from where it left off (`delivered_seq`, starting at the head when it's made: nothing earlier is sent), as an audit stream does, and turns the records that are security events about a person (a user; agents and bots are left out) into SETs, one event each:

| Audit record | SET event |
|---|---|
| `security.finding.raised`, `confirmed` (otherwise), `dismissed`, `resolved` | CAEP `risk-level-change`, when the person's level changes (below): `principal: USER`, `current_level`, `previous_level`, `risk_reason` the rule |
| `security.finding.confirmed`, about a token or SSH key | RISC `credential-compromise`, about the credential's owner (00691: a leaked-token push's finding is about whoever pushed it) |
| `security.frozen`, a person (enterprise-wide) | RISC `account-disabled` (`reason: hijacking` when the detector froze them) |
| `security.unfrozen`, a person | RISC `account-enabled` |
| `security.frozen`, a session | CAEP `session-revoked` |
| `security.frozen`, a token or SSH key | CAEP `credential-change`, `change_type: revoke`; by the detector, RISC `credential-compromise` |
| `security.unfrozen`, a token or SSH key | CAEP `credential-change`, `change_type: update` (a thawed session sends nothing) |
| `security.credential.revoked` | CAEP `session-revoked` for a session, else `credential-change` `revoke` |
| `user.session.revoked` | CAEP `session-revoked` |
| `user.sessions.revoked` | RISC `sessions-revoked` |
| a freeze in one org only | nothing: the account is otherwise as it was |

**Risk levels (00692).** CAEP's `risk-level-change` says that a subject's risk level changed, and `previous_level` is "the previously known level"; omitted, the receiver takes it as unknown. So the level is the person's, and is kept per stream in `ssf_tx_risk`: each finding about them the stream has read, at its severity's level while open (low → LOW, medium → MEDIUM, high and critical → HIGH) and HIGH once confirmed, gone once dismissed or resolved. The person's level is the highest, or LOW with none. A SET goes only when that is not the level the stream last told the receiver, and `previous_level` is the level told (omitted before the first). So a high finding confirmed sends nothing (HIGH was told when it was raised); a medium one confirmed goes MEDIUM → HIGH; dismissing one finding while another is open sends nothing unless the level falls; and LOW is not sent to a receiver never told anything. A person the receiver removed (or a stream that doesn't ask for `risk-level-change`) still has their findings followed, but nothing counts as told until a SET goes.

CAEP events carry `event_timestamp` (the record's time) and `initiating_entity` (`policy` for the detector, `user` for a person's own sign-out, else `admin`). API tokens and SSH keys have no registered CAEP `credential_type`, so they're `hagane-api-token` and `ssh-key` (CAEP allows types agreed with the receiver). The subject is `sub_id`: `iss_sub` (Hagane's issuer and the person's id); on a stream whose owner turned `include_email` on, `aliases` of that and `email` (their address, from their IdP) when Hagane knows one. The SET has `iss`, `aud`, `iat`, `jti`, `sub_id`, one event; never `exp` or `sub`.

**Delivery.** SETs wait in `ssf_tx_events`, at most 7 days (a receiver refuses older ones: Hagane's own does). The worker (every 5 s, one replica per stream by an advisory lock) fills each stream's queue and pushes an enabled push stream's in order (RFC 8935: `Content-Type: application/secevent+jwt`, and the stream's `Authorization` header if it has one) through the egress client (no private addresses unless `HAGANE_SSF_ALLOW_PRIVATE=1`). A 2xx takes a SET off the queue; a 400 (RFC 8935's `{"err", "description"}`) is the receiver refusing it for good, so it's dropped and the stream's `last_error` names it; anything else stops the push and the stream waits, 10 s doubling to 15 minutes, kept in its row so every replica waits it out. Counted as `hagane_ssf_sets_sent_total{outcome}`.

**Tried.** `internal/ssf`'s tests run the transmitter against Hagane's own receiver on one TLS server: discovery, verification, a revoked session that ends the person's sessions at the receiver, a removed subject, and a detector's freeze that freezes them there, plus poll with acks and `setErrs`, push failures and backoff, refusal, and disabling; the follow-ups' tests cover `iss_sub`-only subjects and `include_email`, an owner's pause and disable refusing the receiver (403), a revoked token's 401, a pushed receiver's token refused by the hook, and leaked-token-push revoking one. It was then tried against two other receivers (below).

**Interop trial (2026-12-29).** Hagane at branch signals-ui-trial (on main 24c41139, Go 1.27.5, darwin/arm64), with `HAGANE_SSF_ALLOW_PRIVATE=1`, transmitted to two open-source receivers run locally (nothing went to a hosted service). Push endpoints were HTTPS with a self-signed certificate that Hagane trusted through `SSL_CERT_FILE`. The receivers reached Hagane in Docker at `http://host.docker.internal:18091`, and that was also `HAGANE_BASE_URL`, so `iss` matched what they discovered.

- **caep.dev's Go libraries:** `ssfreceiver` and `secevent` at github.com/SGNL-ai/caep.dev 14c6a3c2 (2026-07-27, MIT), driven by a small harness.
  - Discovery, push stream creation and the stream's configuration: accepted.
  - The verification SET: accepted. It was ES256, its key found in `/ssf/jwks.json` through `jwks_uri`, and `iss`, `aud` and `typ` checked.
  - CAEP `session-revoked` with an `iss_sub` subject: accepted.
  - Refused by the library, not because of Hagane:
    - It has no parsers for RISC or for CAEP `risk-level-change`, so it refused `account-disabled`, `account-enabled`, `credential-compromise` and `risk-level-change` (each a 400 that Hagane drops, naming it in the stream's `last_error`).
    - It has no `aliases` subject format, so it refused every SET about a person with an address from their IdP.
  - Where the library departs from SSF 1.0:
    - It expects 200 from `verify` and `subjects:remove`, where the spec and Hagane answer 204, so the library reports an error although the call worked.
    - It decodes a poll response's `moreAvailable` as a map, so it can't read RFC 8936's boolean, Hagane's included.
    - It sends `max_events` where RFC 8936 has `maxEvents`.
- **quarkus-openid-ssf's receiver:** github.com/quarkiverse/quarkus-openid-ssf b42334e2 (2026-12-20, Apache-2.0), on easyssf 0.9.0 and Quarkus 3.27.6.1, Java 21.0.13. It ran as the `example-receiver-managed-stream` example, which makes its own stream with the receiver's token.
  - Metadata, stream creation, reading the configuration, verification, status `paused` and `enabled` with a reason, and deleting the stream: all accepted, by push and by poll.
  - It took every SET Hagane sent by push and by poll: verification (`opaque` subject, the stream id), `session-revoked`, `credential-change` `revoke`, `account-disabled`, `account-enabled`, `risk-level-change` (raised, confirmed, dismissed) and `credential-compromise`. It parsed `iss_sub` and `aliases` subjects (`iss_sub` and `email`).
  - It needs ES256 allowed in `set-validation.accepted-algorithms`. Without that, it refuses Hagane's SETs as `invalid_key` ("Another algorithm expected"), and it warns that P-256 algorithms are being deprecated for JOSE and suggests ES384, ES512 or RSA of 3072 bits or more. Hagane signed only ES256 then; a receiver can now be set to ES384 (00693, Keys above). That hasn't been tried against this receiver yet.
  - By poll, it refused SETs as "not addressed to this receiver" until `expected-audience` was set to the stream's URL, which is the `aud` Hagane gives a stream with no receiver `audience`. Both the configuration and the SET carry that `aud`, but the receiver doesn't adopt it. Giving the receiver an `audience` when making it avoids this.
- **Found in Hagane, fixed (00691):** a confirmed `leaked-token-push` finding sent RISC `credential-compromise` about the person who pushed the token, not the token's owner. `hagane_ssf_tx_batch` now takes the subject of a confirmed finding about a token or SSH key from the credential (`TestTransmitCredentialCompromiseSubject`), and the trial then saw the owner as the subject.
- **Seen, fixed after (00692):** a confirmed high finding sent `risk-level-change` with `previous_level` and `current_level` both HIGH. Levels are now the person's, and a SET goes only on a change (Risk levels above; `TestTransmitRiskLevels`).
- **Seen, left as it is:**
  - A push endpoint must be `https://` even with `HAGANE_SSF_ALLOW_PRIVATE=1`, so a local trial needs a certificate Hagane trusts.

## 3. Device-bound session credentials (DBSC)

Per the W3C WebAppSec draft (w3c.github.io/webappsec-dbsc, read 2026-12-28): headers `Secure-Session-Registration`, `Secure-Session-Response`, `Secure-Session-Challenge`, `Sec-Secure-Session-Id`; proof JWTs with `typ: dbsc+jwt` and `jti` the challenge.

- **Opt-in per enterprise:** `device_bound_sessions` in the session settings, off by default.
- **Registration.** When it's on, the SPA's `GET /api/ui/user` for a session not yet bound carries `Secure-Session-Registration: (ES256 RS256);path="/login/dbsc/start";challenge="<challenge>"`. (Not the sign-in's own answer: that is a redirect, and the SPA loads `/user` on every start, so sessions made before DBSC was turned on are offered too.) A browser without DBSC ignores it, and its session works as before. One with it makes a key (in the TPM where there is one) and posts a registration JWT, with the public key as its `jwk`, to `/login/dbsc/start`, with the session cookie.
- **Challenges are derived, not stored:** an HMAC, keyed by the session's secret, of the current five-minute bucket; the bucket before is taken too. Offering registration on a read writes nothing, and a challenge can't be used for another session.
- **Start.** Hagane checks the JWT with its own embedded key and its `jti` against the session's challenge, and keeps the public key and a new session identifier on the session, once (a second registration is 400). It sets a short-lived cookie, `__Host-dbsc`, for 10 minutes, audits `auth.session.bound`, and answers the session instructions: `session_identifier`, `refresh_url: /login/dbsc/refresh`, `scope` (`include_site: false`, the whole origin), `credentials` (the cookie, `Secure; HttpOnly; SameSite=Lax; Path=/`).
- **Refresh.** The browser posts to `/login/dbsc/refresh` with `Sec-Secure-Session-Id` (a structured string, or bare as Chromium sends it). Without a proof, or with one that doesn't verify, Hagane answers 403 with `Secure-Session-Challenge: "<challenge>";id="<session id>"`; the browser signs it with the session's key and posts again with `Secure-Session-Response`. A proof that verifies against the kept key (and carries no key of its own) gets a new `__Host-dbsc` and the instructions again. The cookie before stays good until it expires, so a request sent during a refresh still goes through.
- **Enforced.** Once a session is bound, and while its enterprise has DBSC on, `/api/ui` (and so the sync socket) answers a request without a current `__Host-dbsc` with 401 `unauthenticated`, as for no session: a stolen `__Host-session` alone is good for no more than the bound cookie stolen with it, at most 10 minutes. A session that never bound is unaffected; so is a maintenance window's session (kept in Valkey, never bound). Turning DBSC off stops asking for the cookie; it doesn't unbind.
- **While Hagane can't write** (read-only maintenance without the database), no refresh can be written, so the bound cookie isn't asked for, and no binding is offered. The refresh endpoint isn't refused in maintenance otherwise.
- **Ending.** Signing out, or the session ending any other way, makes refresh answer 401, and a 4xx other than 403 ends the browser's DBSC session. An unknown `Sec-Secure-Session-Id` is 401 too.
- The bound cookie's secret is kept hashed on the session with its expiry. Each refresh updates the session's row, so the auth cache drops the old answer.

### Trial in a real browser (2026-12-29)

Hagane from this branch, on its own PostgreSQL, behind a logging HTTPS proxy on `https://localhost` (a self-signed certificate that Chromium trusts by its key, `--ignore-certificate-errors-spki-list`), with `device_bound_sessions` on for acme and the fixture's alice signed in. Playwright 1.66 drove **Google Chrome 159.0.8154.113** (stable) and **Chrome for Testing 159.0.8154.6** (Playwright's build), headless, macOS arm64, a fresh persistent profile each run; DevTools' `Network.enableDeviceBoundSessions` events reported each step. The script and logs are not kept in the repo.

What happened:
- **Registration works.** The SPA's `GET /api/ui/user` (a `fetch`) carried `Secure-Session-Registration`; Chrome posted to `/login/dbsc/start` at once, with `Sec-Fetch-Site: same-origin`, `Origin`, the session cookie and `Secure-Session-Response`. The JWT's header is `{"alg":"ES256","jwk":{"crv":"P-256","kty":"EC","x":…,"y":…},"typ":"dbsc+jwt"}` and its payload only `{"jti":"<challenge>"}`: no `aud` (Chromium has it behind `DeviceBoundSessionsIncludeAudienceClaim`, off), no `iat`. That is what Hagane expects. Chrome took the instructions as they are, and added an exclude rule for the refresh path itself.
- **No flag is needed.** `DeviceBoundSessions` is on by default on macOS and Windows; both builds bound with no `--enable-features` at all (the trial also tried `EnableBoundSessionCredentialsSoftwareKeysForManualTesting`, which made no difference). Where macOS keeps the key wasn't determined.
- **Refresh failed at first, and is fixed.** Chrome sends `Sec-Secure-Session-Id` **bare** (`Sec-Secure-Session-Id: EFaMg…`), not as the draft's structured string (`"EFaMg…"`), and Hagane answered 401 "No such device-bound session", which ends the browser's session (`RefreshFatalError`); every request after it was then 401. Hagane now takes either form (`dbsc.SessionID`: a quoted string, or a bare base64url token).
- **After the fix**, removing `__Host-dbsc` made Chrome hold the next request (a `fetch`, and a navigation), post to `/login/dbsc/refresh` with the id and no proof, take the 403's `Secure-Session-Challenge: "<c>";id="<id>"`, post again with a refresh proof (no `jwk`, `jti` the challenge), and send the held request with the new cookie: 200. Each refresh rotated the cookie.
- **Proactive refresh.** Left alone for 13 minutes, Chrome refreshed about 8 minutes after the cookie was set (2 minutes before its 10-minute `Max-Age`), while the old one was still good, so no request was ever held or refused.
- **Sign-out.** After `POST /logout` the next refresh was 401, Chrome ended its DBSC session (`RefreshFatalError`), and the request went out without either cookie: 401, as for no session.
- **Theft.** `curl` with alice's `__Host-session` alone: 401 `unauthenticated`.

What it showed besides, that Hagane doesn't change:
- **Chromium reads DBSC headers only over HTTPS with a valid certificate** (`URLRequestHttpJob::GetSessionServiceForResponse`), even on localhost: `http://localhost`, as `make serve` runs, never binds. A deployment behind TLS is unaffected.
- **Off-the-record profiles have no DBSC.** Playwright's `browser.newContext()` (and so an incognito window) never registered; a persistent profile did.
- **Every refresh is two round trips**: Chrome had no cached challenge. It would cache one sent in `Secure-Session-Challenge` on any earlier response, but Hagane's five-minute buckets would have moved on by the time a refresh comes, so it isn't worth sending.
- **A proof replays within the challenge's window.** Two refreshes a moment apart sent byte-identical proofs for the same challenge, and Hagane took both: a challenge is good for up to ten minutes, for any number of refreshes. Capturing a proof needs the TLS stream or the browser's memory, not the disk DBSC defends, so this stays; making challenges single-use would need a write per challenge.

## Decisions taken

Where Dan might disagree:
1. **Risky operations are marked in the spec** (`x-step-up: true`), not in code, plus handler checks for changes inside an operation (making a repo public, a hook's new URL or confidential events). Dan agreed the list on 2026-12-29 and added webhooks and `updateRole`; push mirrors came with webhooks, as the bigger exfiltration path. Secrets and rulesets aren't on it, as they're everyday work; nor is `createRole` (a new role grants nobody anything) or `deleteRole` (refused while anyone holds it).
2. **Step-up applies to sessions only.** A token isn't asked to step up for a risky operation: making the token was a risky operation. A token *is* refused writes while its person is marked, until they step up in a browser.
3. **A marked session needs step-up for every write,** and keeps its reads.
4. **Max age is per enterprise** (default 15 minutes), not per provider. ACR stays per provider, as `required_acr` is.
5. **Sessions without an identity provider** (only the fixtures make them) are never asked to step up for a risky operation, since there's nowhere to send them. If one is marked, it is refused writes with no `sign_in`.
6. **The session keeps its secret on step-up.** It isn't rotated: the cookie was already this browser's.
7. **`authenticated_at` is the IdP's time** (`auth_time`, `AuthnInstant`), not the session's start, so a silent sign-in at an IdP that remembered the person counts as when they really signed in. A step-up's answer without `auth_time` is refused.
8. **403, not 401,** for `step_up_required`, also for tokens (which get RFC 9470's header besides), so clients that drop a token on 401 don't.
9. **SSF receiver config is per identity provider,** and subjects are matched only to people linked to that provider. Email subjects match a person's verified email from that provider.
10. **RISC account-disabled and account-purged freeze the person** (reversible) rather than deactivate them: deactivation is SCIM's, and a SET shouldn't be able to do more than an owner can undo. Session-revoked revokes only that provider's sessions, not tokens. Disabled and purged also revoke the person's API tokens by default (Dan, 2026-12-28: not every org deprovisions through SCIM); a receiver's `revoke_tokens: false` leaves them to SCIM. Revoked tokens don't come back when the person is unfrozen.
11. **No push authorization header** from the transmitter: the SET's signature is what authenticates it.
12. **Hagane transmits its own signals** (2026-12-29): streams are per enterprise, managed by receivers with owner-made tokens; owners can also make push streams themselves. Every record goes from the audit log, so a SET is sent only for what was audited, after it committed.
13. **DBSC is enforced only for sessions that bound,** and the bound cookie lives 10 minutes.
14. **DBSC is offered on the SPA's `GET /user`,** not on the sign-in redirect, and its challenges are derived from the session's secret rather than stored.
15. **A bound session isn't asked for its bound cookie while Hagane can't write,** since no refresh could renew it; refusing would sign everyone out for the window.
16. **A refused bound session answers 401 `unauthenticated`,** the same as no session, so the SPA sends the person to sign in; it doesn't name DBSC to the caller.
17. **SETs have keys of their own**, not the issuer's, so they can't be mistaken for tokens.
18. **Default subjects are ALL**, and the receiver's `remove_subject` leaves people out; agents and bots are never subjects.
19. **An owner's pause or disable sticks** (Dan, 2026-12-29; it was "a receiver can change its stream's status, including undoing an owner's pause"): the receiver gets 403 until an owner changes it.
20. **One org's freeze isn't sent**: RISC has no event for "frozen in part of the account".
21. **Email in subjects is opt-in per stream** (Dan, 2026-12-29), an owner's choice only.
22. **A leaked receiver's token is revoked, not frozen** (Dan asked for `hgssf_` in the scan, 2026-12-29; revoking over disabling the receiver is this design's choice): its push streams keep delivering, and an owner issues a new token.

## Open questions for Dan

- ~~Is the risky-operation list right?~~ Dan, 2026-12-29: yes, and add `createRepoWebhook`, `createOrgWebhook` and `updateRole`. Done, with `createRepoMirror` and a hook's new URL or confidential events (§1).
- Should `new-network`'s response become `step_up` in enforce mode? It is `step_up` now, but the rule ships in `notify`.
- ~~DBSC is untried in a real browser.~~ Dan, 2026-12-29: trial it with Playwright. Done in Chrome 159 (§3, "Trial in a real browser"): one mismatch, the bare `Sec-Secure-Session-Id`, fixed.
- Transmitting: is the event table right? In particular a confirmed finding about a credential as RISC `credential-compromise`, a detector's credential freeze as `credential-compromise` while an owner's is `credential-change`, and no SET for one org's freeze.
- Should a new stream be able to start from earlier in the log (as an audit stream's backfill), and should a stream-updated SET be sent when the owner changes its status? SSF 1.0 §8.1.5 says a transmitter that pauses or disables a stream MUST send one first; Hagane doesn't yet, so a receiver learns of an owner's pause only from `GET /ssf/status` or the 403.
