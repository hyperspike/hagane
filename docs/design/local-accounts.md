# Local accounts (design, 2026-12-29)

Status: LA1 built (00628, 2026-12-29); LA2 built (00629, 2026-12-29); LA3 built (00630, 2026-12-29); LA5 built (00631, 2026-12-29); LA4 (forge-operator) not started here. Roadmap, Enterprise and identity: "Local accounts with
passkeys, for installs without an IdP". Dan, 2026-12-29: local accounts are
for **installs without an IdP** and for **break-glass owners**, and sign in
with **a passkey, or a password with TOTP**; owners always with a
passkey, and the breached-password check configurable. Migrations
00628–00635.

Today every person comes from an identity provider: they are linked to an
IdP subject (`external_identities`) by SCIM or at first sign-in, and Hagane
keeps no passwords. That makes the smallest install, one pod on one
Postgres, need an IdP before anyone can sign in, and leaves an enterprise
with nobody able to sign in while its IdP is down.

## 1. What a local account is

A local account is a person whose sign-in Hagane checks itself. It is
everything else a person is: a principal, a login, org memberships, seats.

- **A provider of kind `local`.** Each enterprise has at most one,
  slug `local`, made when local accounts are turned on (§5). A local
  account is linked to it through `external_identities` like any person,
  with the principal's id as the subject. Sessions, `hagane_login`,
  sign-out, the list of sessions, the audit records and the licence's seat
  check stay as they are; only how the person proves who they are is new.
- **A person has one provider.** A local account isn't also an IdP
  person. An owner who should be able to break the glass (§4) has a local
  account of their own, beside their IdP account, with another login
  (`ann-local`).
- **SCIM never touches one.** SCIM's view is per provider, so an IdP's
  SCIM can't see, change or deactivate a local account.

## 2. Credentials

A local account has at least one of:

- **Passkeys**, as built for the second factor (00540, go-webauthn,
  `userVerification: required`), now also used to sign in: a
  discoverable-credential assertion (`residentKey: required` for a local
  account's passkeys) names the person, so sign-in asks for nothing else.
- **A password with TOTP.** The two together; neither alone signs in.
  - The password: 12 to 256 characters, any characters, normalised to NFC;
    no composition rules (NIST SP 800-63B). Refused when it is the login,
    a breached password, or one of the account's last 5. Breached means
    in Hagane's bundled list (the top 100,000, in the binary), and, when
    the install sets `HAGANE_PWNED_PASSWORDS_URL`, in a Pwned Passwords
    range API there: Have I Been Pwned's
    (`https://api.pwnedpasswords.com`) or a mirror of it inside the
    network. Only the first 5 hex digits of the password's SHA-1 leave
    Hagane (k-anonymity), with padding on. Unset, as by default, Hagane
    makes no call; when the API doesn't answer within 2 seconds, the
    bundled list decides alone, and the miss is logged and counted. Hashed with argon2id (m=64 MiB, t=3, p=2, a 16-byte
    salt), the parameters stored with each hash so they can be raised;
    a sign-in with old parameters rehashes.
  - TOTP: RFC 6238, SHA-1, 6 digits, 30 seconds, ±1 step; the secret
    sealed as other secrets are (`secrets.Seal`, so it follows the
    enterprise's KMS). A code is accepted once (the last used step is
    kept).
  - Recovery codes: 10, shown once at enrolment, each usable once in place
    of a TOTP code, hashed like passwords. Using one tells the person and
    their owners.
- **Never for Git or the API.** Git over HTTPS, the API and the CLI take
  tokens, as today; Basic auth with a password is refused, as GitHub does.

An enterprise can require passkeys only (§5); then the password form isn't
offered, and existing passwords stop working at the next sign-in.

**Owners always use a passkey.** A local account that is an enterprise
owner, or is invited as one, enrols and signs in with a passkey only,
whatever `local_credentials` says; it has no password. So the first owner
of an install without an IdP enrols with a passkey, and an owner can't be
made of an account that has only a password until it adds one. The admin
policy of 00540 (passkeys required of admins) holds for local owners
without being turned on.

## 3. Enrolment and recovery

There is no sign-up and no self-service reset: a reset by email is a
password by another name.

- **An invitation** is a one-time link, valid 7 days, for one login. It
  makes the account on first use: the person picks a passkey, or a
  password and TOTP (as the enterprise allows), and gets recovery codes.
  It is made by:
  - an enterprise owner, `POST /enterprises/{e}/local-accounts`
    (`{login, name, email, owner}`), which answers with the link and
    mails it when mail is set up; marked `x-passkey: two-person` (LA3,
    since `owner` makes a break-glass owner);
  - the CLI, for the first owner of an install with nobody in it:
    `hagane local-account invite <enterprise> <login> [--owner] [--out FILE]`.
    `--owner` makes the account an enterprise owner once enrolled.
- **Recovery** is a new invitation for the same account (`POST
  .../local-accounts/{login}/reset`, `x-passkey: two-person`): enrolling
  with it replaces every credential and signs out every session. The
  person and every owner are told. The CLI's
  `hagane local-account reset <enterprise> <login>` is the last resort
  for the last owner, as `hagane passkeys reset` is today.
- **forge-operator:** on a Hagane with no identity provider, a person's
  User is a local account: the operator invites them and writes the link
  to the Secret `<user>-invite` (and Hagane mails it if it can), and
  `loginName` isn't needed. With an IdP, people stay SCIM's.

## 4. Break-glass owners

With an IdP, local accounts are for owners only (§5 `owners`), so the
enterprise can be reached while its IdP is down or misconfigured.

- Only enterprise owners may hold one, at most 3 per enterprise.
- Signing in with one is an event every owner is told of, by mail and in
  their security notices, and is a security signal of its own.
- Its sessions last 8 hours and can't be extended.
- It signs in with a passkey only, which can't be phished (§2: owners
  always do).

## 5. Policy

An enterprise setting, `local_accounts`:

| Value | Who may have a local account | Default when |
| --- | --- | --- |
| `on` | anyone the owners invite | the enterprise has no identity provider |
| `owners` | enterprise owners only (§4) | it has one |
| `off` | nobody | never by default |

And `local_credentials`: `passkey_or_password` (default) or `passkey`.

- Adding the first identity provider doesn't change the setting by
  itself: the owners are told that `on` lets people bypass the IdP, and
  asked to choose.
- Changing either setting is `x-passkey: two-person`. Turning local
  accounts off disables the accounts (it doesn't delete them), and their
  sessions end.

## 6. Signing in

The sign-in page offers the enterprise's providers, `local` among them.
The local form is Hagane's own page in the SPA:

- **A passkey:** one button; the browser offers the person's passkeys for
  the relying party.
- **A password:** the login, the password, then the TOTP code, in one
  form. A wrong answer says only that the sign-in failed, never which part
  was wrong or whether the login exists.
- **Guessing is limited in Postgres**, not only in the rate limiter,
  because the single pod has no Valkey and the limiter's in-process buckets
  don't add up across replicas: each account counts failed attempts
  (00629, `local_sign_in_failures`). After 5, it waits 1 minute, doubling to at most 1 hour, and the
  person is told after 10. An account is never locked out for good, since
  that would let anyone lock out an owner. Per address, the rate limiter's
  login bucket applies as today.
- **Step-up** (`step_up_required`) for a local session is a fresh passkey
  assertion, or the password and a TOTP code again; the session's
  `authenticated_at` moves as it does after an IdP step-up.
- **The maintenance window** treats local sign-in as IdP sign-in.

## 7. Lifecycle

Nothing outside Hagane deprovisions a local account, so:

- Enterprise settings › People lists local accounts with their last
  sign-in, and owners get a notice naming accounts unused for 90 days. Owners disable or delete them by hand, as they would a bot.
- An account can be disabled (`disabled_at`), which ends its sessions,
  and deleted, which removes its credentials and follows the existing
  rules for a person's data.
- Local accounts take seats like any person.

## 8. Data

Each slice has its own migration, so slices built at once don't collide:

- 00628 (LA1): `identity_providers.kind` gains `local`;
  `enterprises.local_accounts`; `local_invitations` (hash of the token,
  enterprise, login, owner flag, expiry, `used_at`, who made it).
- 00629 (LA2): `enterprises.local_credentials`; `local_passwords`
  (principal, argon2id hash and parameters, `changed_at`, the last 5
  hashes); `local_totp` (principal, sealed secret, last step);
  `local_recovery_codes` (principal, hash, `used_at`);
  `local_sign_in_failures` (principal, count, `until`).
- 00630 (LA3): what break-glass needs beyond the policy value `owners`
  (the session cap, the signal), if any.
- 00631 (LA5): what lifecycle needs (`disabled_at`, if people lack one).
- Row security as for other per-person tables.
- Passkeys stay in `passkeys` (00540).

## 9. Slices

| Slice | What |
| --- | --- |
| **LA1** | The `local` provider, invitations (API and CLI), passkey sign-in and enrolment, policy `on`/`off`. Enough for one pod without an IdP. |
| **LA2** | Passwords with TOTP and recovery codes, `local_credentials`, the failure counter. |
| **LA3** | Break-glass: policy `owners`, the limits and notices of §4. |
| **LA4** | forge-operator: person Users as local accounts on a Hagane without an IdP. |
| **LA5** | Lifecycle: the People list, the inactivity notice. |

## LA1 as built (2026-12-29)

The `local` provider, invitations, passkey sign-in, enrolment and
step-up, and the policy, in migration 00628. Where it differs from, or
settles, what is above:

- **Sign-in isn't part of the API**, as an IdP's isn't: the sign-in page
  posts JSON to `internal/login` (`local.go`):
  `POST /login/{idp}/passkey/options` (`{step_up, return_to}`),
  `POST /login/{idp}/passkey` (`{credential}`, answering 303 with the
  cookie), `POST /login/{idp}/invitation` (`{token}`: whose it is, and the
  creation options) and `POST /login/{idp}/invitation/enrol`
  (`{token, credential, name}`). `GET /login/{idp}` and its step-up send
  the browser to the sign-in page. Each ceremony is kept in `login_states`
  with WebAuthn's session data where an IdP's PKCE verifier goes, so the
  maintenance window's Valkey path takes it unchanged.
- **The link** is `/login?provider=<slug>#invitation=<token>`: the token
  is in the fragment, so it reaches no server log and no Referer, and the
  page takes it off the address at once.
- **The slug** is `local` for the first enterprise to have one, and
  `local-<enterprise>` after, since providers' slugs are unique in the
  install. The provider is made by the first invitation, not when the
  policy is turned on, and the enterprise's IdP API doesn't list it.
- **Permissions:** `enterprise.idps.read` and `.write` (who controls
  sign-in controls every account); no new permission.
- **The API never invites an owner:** `--owner` is the CLI's. LA3 may add
  `owner` to the body for break-glass owners.
- **`owners`, in LA1,** means only owners are invited, sign in or are
  reset, and switching to it ends other local accounts' sessions. The cap
  of 3, the 8-hour sessions, the notices and the signal are LA3's.
- **The default** is `on` for every new enterprise; 00628 set `owners` for
  those that had a provider already. Adding one later changes nothing, and
  the notice asking owners to choose isn't built (LA3).
- **`off`** disables the provider (`disabled_at`, which authentication
  already honours) and revokes its sessions; `on` again lets the accounts
  sign in, but ended sessions stay ended.
- **A reset** is told when it is made (security notices `local_reset` to
  the person, `local_reset_owner` to the other owners, naming the account),
  since a reset someone didn't ask for is what they need to hear of before
  it's used. A newer invitation for a login replaces its open one.
- **Passkeys:** enrolment asks for a discoverable, user-verified one and
  refuses one the browser says isn't discoverable (`credProps`); a local
  account adding one in Settings › Passkeys is asked for a discoverable one
  too, and can't remove its last. An owner's `resetMemberPasskeys` on a
  local account still removes them all: it then can't sign in until reset.
- **amr/acr:** a passkey sign-in says `hwk` (or `swk` for a synced one),
  `user` and `mfa`, with acr `phr`.
- **Not in LA1:** recovery codes (§3 says enrolment gives them; they come
  with LA2's passwords), the CLI mailing a link, and a local session
  satisfying an org that requires an IdP (§4's break-glass, LA3).

Seams for the slices after: LA2's password path finds the account by
login, checks the password and TOTP, and joins `localSignedIn` in
`internal/login/local.go` (the policy re-check, then `finish` or
`finishStepUp`); its reset adds the password, TOTP and recovery codes to
what `hagane_local_enrol` removes; `DeleteUserPasskey`'s last-passkey rule
allows it when a password is set. LA3 extends
`enterprises.local_accounts`' `owners` in `hagane_local_invite_make`,
`hagane_local_account` and `hagane_local_policy_apply`. LA5's People list
reads `local_invitations` and the local provider's `external_identities`.

## LA2 as built (2026-12-29)

Passwords with TOTP, recovery codes, `local_credentials` and the failure
counter, in migration 00629 and `internal/localpw`. Where it differs
from, or settles, what is above:

- **Sign-in and enrolment** are more of `internal/login`'s JSON posts
  (`localpassword.go`): `POST /login/{idp}/password`
  (`{login, password, code, step_up, return_to}`, 303 with the cookie;
  `code` is a TOTP code, or a recovery code in its place),
  `POST /login/{idp}/invitation/totp` (`{token}` → `{secret, uri, qr}`:
  the new secret, kept sealed in the ceremony's `login_states` row) and
  `POST /login/{idp}/invitation/enrol-password` (`{token, password,
  code}` → 200 `{recovery_codes, location}` with the cookie set, so the
  page can show the codes once). `POST /login/{idp}/invitation` says
  `password: true` when the account may choose one. A refused password
  answers 400 without taking the ceremony, and a wrong code begins it
  again with the same secret, so the person doesn't scan anew.
- **The API**, for the account itself (`user.passkeys.read`/`.write`,
  surface `ui`, sessions only): `getLocalCredentials`
  (`GET /user/local-credentials`), `startLocalTotp`
  (`POST …/totp-registrations`: a pending secret, 10 minutes, with the
  QR code as rows of modules the SPA draws as one SVG path),
  `setLocalPassword` (`PUT …/password`: a first one needs the pending
  app's code and answers 10 `new_recovery_codes`; a change needs
  `current_password`), `confirmLocalTotp` (`PUT …/totp`),
  `createLocalRecoveryCodes` (`POST …/recovery-codes`) and
  `deleteLocalPassword` (`DELETE …/password`, refused without a passkey).
  The writes but `startLocalTotp` are `x-step-up` and `x-passkey:
  required`: someone with a passkey confirms with it, so a stolen session
  can't add a password to come back with; a password-only account answers
  with its fresh sign-in. The policy is the same operation as LA1's
  (`updateLocalAccountPolicy`, two-person), with `local_credentials`
  beside `local_accounts`. `/identity-providers` says `password` for a
  local provider that takes them.
- **Recovery codes** are 10 of 12 characters (`xxxx-xxxx-xxxx`, about 59
  random bits), kept as SHA-256, not argon2id: they are random, so a slow
  hash would add nothing, and checking one is then a lookup rather than
  ten argon2id runs. They come with a password only (they stand in for
  its TOTP code), so a passkey enrolment gets none: its recovery is a
  reset. Using one is told (`local_recovery_used` to the person,
  `local_recovery_used_owner` to every owner) and audited
  (`auth.local.recovery_code`).
- **The TOTP secret** is sealed by the instance's secret store, bound to
  `hagane:local_totp.secret:<principal>`, not under the enterprise's own
  key: sign-in has no enterprise scope to open it in, and a tenant key
  that is down shouldn't lock people out. Without a secret store, the
  authenticator app can't be set up (503), so such an install takes
  passkeys only.
- **The bundled list** is the UK NCSC's top 100,000 (from Have I Been
  Pwned, by way of SecLists, MIT: `internal/localpw/breached.LICENSE`),
  only its 1,197 entries of 12 characters or more, NFC and lowercased; a
  password is compared without regard to case. The range API is asked
  with `Add-Padding: true` and a 2-second timeout; its answers are counted
  in `hagane_pwned_password_lookups_total{result}`.
- **Argon2id** hashes are PHC strings (`$argon2id$v=19$m=65536,t=3,p=2$…`),
  so a hash says its parameters; a sign-in with other parameters than the
  server's rehashes. The history keeps the last 5 hashes, the current
  one's first, so a new password can't be any of the last 5. A login
  nobody has costs the same argon2id run, so timing doesn't tell.
- **Failures** count per account in `local_sign_in_failures`, every wrong
  answer alike (password, code, a code used again), also for an account
  that has no password. From the fifth, the next attempt waits (1, 2, 4
  … minutes, at most 60), answered 429 with `Retry-After` and "Too many
  sign-ins with this login failed": that, unlike a wrong answer, says the
  login exists. The tenth tells the person (`local_failures`). A sign-in
  that works forgets them.
- **Passkeys only** (`local_credentials: passkey`) keeps passwords
  stored and refuses them at sign-in ("signs in with a passkey only
  now"), only once the password and code were right; sessions already
  signed in go on. An account with no passkey then needs a reset.
- **Owners:** an owner's invitation and account are refused a password
  (`passkey_only`). Making an owner (`enterprise_members`, a trigger) of
  an account with a password is refused while it has no passkey, and
  with one removes its password, TOTP and recovery codes.
- **A reset** removes the password, TOTP, recovery codes and failures
  with the passkeys. `hagane_local_enrol` is now 00629's, on
  `hagane_local_enrol_as` (the invitation's checks and the account, without
  the credential), which `hagane_local_enrol_password` shares.
- **amr/acr:** a password sign-in says `pwd`, `otp`, `mfa`, and no acr.
- **Not during a maintenance window:** a password sign-in writes (the
  code's step, the failures), so it waits with the other writes; a
  passkey sign-in goes on.
- **Last passkey:** `deleteUserPasskey` lets a local account remove its
  last one when it signs in with a password and TOTP (not an owner, and
  the enterprise takes passwords).
- **Not in LA2:** a notice when a password changes, and ending other
  sessions when it does; the CLI (`hags`) has no commands for these.

## LA3 as built (2026-12-29)

Break-glass owners, in migration 00630. Where it settles what is above:

- **What break-glass is:** a local account that is an enterprise owner,
  in an enterprise that has an identity provider not of kind `local`
  (disabled or not), whatever `local_accounts` says. Without an IdP there
  is nothing to break past, so an install's local owners are just owners:
  no cap, no notices, 12-hour sessions as before.
- **At most 3** (`localaccount.MaxBreakGlassOwners`), counting the
  enterprise's local accounts that are owners and its open, unexpired
  invitations to be one (a login's own open invitation aside, since a new
  one replaces it). Refused with `owner_cap` when an invitation is made
  (API 409 `owner_cap`, the CLI's error), when one is used (an invitation
  made before the IdP was added; the enrolment page says why), and by a
  trigger on `enterprise_members` when a local account is made an owner
  some other way (`hagane enterprise owner`, raising `local_owner_cap`).
  Accounts over the cap when the IdP arrives stay; nobody new joins them.
  The invitation locks the enterprise row, so two can't take the last
  place.
- **The API invites owners:** `inviteLocalAccount` takes `owner`; only an
  enterprise owner may set it (`hagane_local_invite` checks
  `hagane_local_owner`, so a custom role with `enterprise.idps.write`
  doesn't make owners; 403 otherwise). The operation is now
  `x-passkey: two-person` (was `required`): x-passkey is per operation, and
  a handler can't raise a check the gate already took, so every
  invitation needs a second owner when the enterprise's two-person rule
  is on, and only a passkey otherwise. `resetLocalAccount` never sets
  `owner`: a reset keeps what the account is.
- **Told, every time:** a trigger on `credentials` (sessions only) tells
  every owner of the enterprise, the account itself among them, with a
  security notice `local_break_glass` (mailed; `actor_login` and
  `subject_login` are the account's login) as a break-glass session is
  written. During a maintenance window the session is in Valkey, so they
  are told when the window's flush writes it (once, however often it is
  flushed). The audit's `auth.login` carries `break_glass: true`.
- **The signal** is `auth.break_glass` (detail `login`, `provider`, and
  `maintenance` during a window), raised by `internal/login` through
  `Options.Signal` (`server.RecordSignal`, so it is enriched with the
  network like any other) once the session exists. Custom rules may match
  it (`detect.Classes`, the rule spec's enum). There is no built-in rule
  for it, since every owner is told anyway, and it isn't an audit stream
  class yet (that needs its OCSF mapping).
- **8 hours** (`localaccount.BreakGlassSession`): the same trigger keeps
  `expires_at` at most `created_at + 8 hours` on insert and on any update
  of either, so nothing extends one; a window session is made with the
  same cap. Adding the IdP caps the local owners' sessions already open.
  The idle timeout is the provider's, as before.
- **Single sign-on:** `hagane_sso_satisfied` (00245's) takes a
  break-glass owner's session, or window session, as meeting an org's
  required IdP. Only sessions: a break-glass owner's tokens have no
  identity at the IdP, so they don't, nor does git (gitdb unchanged).
- **The first IdP** (an `identity_providers` trigger, kinds other than
  `local`): with local accounts `on` and nobody holding one or invited to
  one, the setting becomes `owners`, the default with an IdP, and nobody
  is told; with `on` and some, it stays, and every owner gets
  `local_idp_added` (`subject_login` is the IdP's slug; `actor_login` who
  added it, or `hagane` for the CLI) asking them to choose. `owners` and
  `off` stay as they are; a second IdP does nothing.
- **`owners`** now also revokes open invitations for people who wouldn't
  be owners (they could no longer be used).
- **The policy** (`getLocalAccountPolicy`) says `break_glass`,
  `owner_accounts` and `max_owner_accounts`; the settings page shows them
  and has an owner checkbox for invitations.
- **Not in LA3:** a UI for security notices of `reason: passkey` (they
  are mailed, and in the notices API, as LA1's are); a built-in detection
  rule and an audit stream class for `auth.break_glass`; the step-up of
  a break-glass session is LA1's (a fresh passkey) and isn't capped
  further.

## LA5 as built (2026-12-29)

The People list, disabling, enabling and deleting local accounts,
revoking invitations, and the inactivity notice, in migration 00631.
Where it differs from, or settles, §7:

- **The API** (`enterprise.idps.read` to read, `.write` to change, as
  LA1; tokens work, so forge-operator's enterprise-owner bot can use them):
  - `GET /enterprises/{e}/local-accounts` (`listLocalAccounts`): the
    accounts by login (`login, name, email, owner, status`
    `active|disabled`, `disabled_at, credentials` (`passkey`, and LA2's
    `password` and `totp`), `passkeys, created_at, last_sign_in_at, last_used_at,
    inactive`) and the open invitations, newest first (`id, login, name,
    email, owner, reset, created_at, expires_at, expired, created_by`),
    with `inactive_days` (90). Open means neither used nor replaced:
    expired ones are listed, marked, until replaced or revoked.
  - `GET /enterprises/{e}/local-accounts/{login}` (`getLocalAccount`):
    one login's `state`, `invited` (an open invitation, no account yet),
    `enrolled` or `disabled`, with its `account` and open `invitation`
    when it has them; 404 for neither. For forge-operator (LA4), which
    follows one person.
  - `POST .../local-accounts/{login}/disable` (`disableLocalAccount`,
    `x-passkey: required`) and `.../enable` (`enableLocalAccount`,
    `two-person`, since it gives sign-in back, as a reset does): 200 with
    the account. `DELETE .../local-accounts/{login}` (`deleteLocalAccount`,
    `required`): 204. Not your own (409 `yourself`), nor the enterprise's
    last owner who can act (409 `last_owner`).
  - `DELETE /enterprises/{e}/local-invitations/{invitation_id}`
    (`revokeLocalInvitation`, not passkey-gated: it only takes a link
    away): 204, 404 when it was used or replaced.
  - Audited `localaccount.disabled`, `.enabled`, `.deleted` (resource
    `principal:<id>`, detail `login, owner, changed`) and
    `localaccount.invitation.revoked` (resource `local_invitation:<id>`).
- **Disabled is `principals.disabled_at`**, not a deactivation: every
  session and token the account and its agents hold is revoked, its open
  invitations too, its sign-in answers `disabled`, and
  `hagane_authenticate` refuses a disabled person's credentials and their
  agents'. It keeps its data and its seat and isn't purged. Enabling
  clears it; what disabling ended stays ended. A reset of a disabled
  account may be made and used, but the account still can't sign in until
  enabled.
- **Deleted is a deactivation**, as SCIM's (`hagane_scim_set_active`, so
  its agents go too, and the enterprise's retention purges it, legal holds
  and all), plus its passkeys, password, TOTP, recovery codes and open invitations
  removed and its link to
  the local provider removed: it isn't a local account any more, isn't
  listed, can't sign in and can't be reset. Its login stays taken until
  the purge.
- **Last sign-in** is the newest session the local provider made for it;
  **last used** the newest making or use of any of its credentials, or its
  enrolment. Inactive is last used more than 90 days ago, and not
  disabled.
- **The inactivity notice** is a security notice, `passkey_event`
  `local_inactive`, naming the account (`subject_login`), to each owner of
  the enterprise who can act (not deleted or disabled, and not the account
  itself), mailed by the security emails with a link to Enterprise
  settings › Local accounts (as `local_reset_owner`'s now is too). The
  sweep (`RunLocalAccounts`, hourly, `hagane_local_inactive_notices`) tells
  each owner once for each stretch unused: not again until the account has
  been used since. Not while local accounts are `off`. One notice per
  account, not one naming several.
- **A restore** replays `localaccount.disabled`, `.deleted` and
  `.invitation.revoked` (`hagane_restore_replay`, wrapping
  `hagane_restore_replay_00622`). Enabling isn't replayed: losing it
  leaves the account disabled, the safe side.
- **Org export** has nothing to add: local accounts, like IdP identities
  and passkeys, are the enterprise's, not an org's. No new table.
- **Seams:** `hagane_local_account` now wraps LA3's
  (`hagane_local_account_00630`, which says `break_glass`) to add
  `disabled`; LA2's `hagane_local_password_account` reads it, so a
  disabled account's password sign-in is refused too (after its password
  and code, as any other refusal). The constraint on
  `security_notices.passkey_event` allows every slice's events. The list's
  `credentials` has LA2's kinds (`hagane_local_accounts` says whether a
  password and an authenticator app are set up).

## Service accounts (2026-12-29)

Dan, 2026-12-29: forge-operator invites the local accounts its User
resources declare (LA4) with its token, the enterprise bot
`hagane operator-token` makes, and that has to keep working when the
enterprise requires passkeys, which otherwise refuses every token every
passkey-gated operation (passkey-admin-approval.md §2, Tokens). So:

- A **service account** is an enterprise's own bot: `principals.kind`
  `bot` with `org_id` NULL, in that enterprise. An org's bot isn't one,
  even made an enterprise owner, nor is a person's token or an agent's.
- `inviteLocalAccount` is marked `x-passkey-service: allow`: with the
  passkey policy `required`, a service account's token may invite someone
  who won't be an owner, and the exception covers its two-person check
  too (a bot has no passkey, and nobody to ask for the second one).
- An **owner invitation** still needs a person with a passkey (and,
  with the two-person rule, a second owner), as do `resetLocalAccount`,
  the policy, disabling, enabling and deleting.
- The audit record (`localaccount.invited`) names the bot as the actor
  and says `passkey_exempt: "service_account"`.
- Where: `passkeyGate` and `passkeyServiceExempt` in
  `internal/server/passkeys.go`, from specmeta's `PasskeyService`. No
  migration.

## Decided (Dan, 2026-12-29)

1. Local accounts are for installs without an IdP and for break-glass
   owners.
2. A local account signs in with a passkey, or a password with TOTP.
3. A break-glass sign-in is a passkey (§4).
4. Owners' local accounts always use passkeys, with or without an IdP
   (§2).
5. The breached-password check is configurable: the bundled list always,
   and a Pwned Passwords range API (HIBP or a mirror) when
   `HAGANE_PWNED_PASSWORDS_URL` is set (§2).
6. LA3's deviations from the design are accepted (2026-12-29): with the
   two-person rule on, inviting anyone is two-person (x-passkey is per
   operation, so not owner invitations only); the enterprise's first IdP
   silently makes local accounts `owners` when nobody has one or is
   invited to one; and an owner's local account is break-glass whenever
   the enterprise has an IdP not of kind `local`, disabled or not.
7. A service account's token may invite a local account that won't be an
   owner while passkeys are required, its two-person check included
   (Service accounts, above); an owner invitation still needs a person.
