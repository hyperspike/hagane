# Step-up, Shared Signals and device-bound sessions (design, 2026-12-28)

The last open items of [security signals](security-signals.md) (§7, slice 7, and §5.2's `step_up` response): roadmap "Step-up at the IdP for risky actions; OpenID Shared Signals (SSF); device-bound sessions (DBSC)". Three slices, in this order.

Status: landed 2026-12-28, migrations 00364–00366. DBSC tried in Chrome 159 on 2026-12-29 (§3). Not tried against a real IdP or a real SSF transmitter: the tests use the in-test OIDC provider (`login/idptest`), crewjam's IdP, a fake SSF transmitter and a software DBSC key.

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

## 2. OpenID Shared Signals: receiving CAEP and RISC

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

### Transmitting: not built

Transmitting Hagane's own signals needs a transmitter's configuration metadata, the stream management API (create, read, update, delete, status, subjects, verification) with receiver authentication, a signing key and JWKS, and push delivery with retries. That isn't cheap, and no receiver has asked for it, so it's left out. The webhook delivery and audit streams carry Hagane's findings today.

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
12. **No SSF transmitter** (above).
13. **DBSC is enforced only for sessions that bound,** and the bound cookie lives 10 minutes.
14. **DBSC is offered on the SPA's `GET /user`,** not on the sign-in redirect, and its challenges are derived from the session's secret rather than stored.
15. **A bound session isn't asked for its bound cookie while Hagane can't write,** since no refresh could renew it; refusing would sign everyone out for the window.
16. **A refused bound session answers 401 `unauthenticated`,** the same as no session, so the SPA sends the person to sign in; it doesn't name DBSC to the caller.

## Open questions for Dan

- ~~Is the risky-operation list right?~~ Dan, 2026-12-29: yes, and add `createRepoWebhook`, `createOrgWebhook` and `updateRole`. Done, with `createRepoMirror` and a hook's new URL or confidential events (§1).
- Should `new-network`'s response become `step_up` in enforce mode? It is `step_up` now, but the rule ships in `notify`.
- ~~DBSC is untried in a real browser.~~ Dan, 2026-12-29: trial it with Playwright. Done in Chrome 159 (§3, "Trial in a real browser"): one mismatch, the bare `Sec-Secure-Session-Id`, fixed.
