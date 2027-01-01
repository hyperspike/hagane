# OAuth apps: signing in to Argo CD (and others) with Hagane

Hagane is an OAuth 2.0 authorization server and OpenID Connect provider.
A tool registered as an **OAuth app** signs people in through Hagane and
learns who they are, their email and their groups; with API scopes, it
can also act as them. This page sets up Argo CD; any OpenID Connect
client works the same way. The design is in
[tool-compat §5](../design/tool-compat.md).

## What Hagane serves

- **The issuer** is Hagane's URL, `https://<hagane>`. Discovery is at
  `https://<hagane>/.well-known/openid-configuration` and the keys at
  `https://<hagane>/.well-known/jwks.json`: the issuer gitdb already
  trusts.
- **Endpoints**, all listed in discovery:
  - authorization: `/login/oauth/authorize` (`response_type=code` only);
  - token: `/login/oauth/token`, also served at `/oauth/token` and, for
    tools written for Gitea, `/login/oauth/access_token`;
  - userinfo: `/login/oauth/userinfo`, `GET` or `POST` with the access
    token as a Bearer token.
- **Scopes:** `openid`, `profile` (`preferred_username`, `name`), `email`
  (`email`, `email_verified`: the address from the person's identity
  provider) and `groups`. They only say who the person is: a token with
  only these can call userinfo and nothing else. Hagane's API scopes
  (`repo:read` and the rest, in discovery's `scopes_supported`) let the
  app act as the person, within what they may do.
- **`groups`** is each org the person is in, and `<org>:<team>` for each of
  their teams: `infra`, `infra:admin`, `infra:readers`.
- **`sub`** is the person's id, which never changes. `preferred_username`
  is their login, which can.
- **ID tokens** are signed ES256 with the issuer's key, last an hour, have
  `aud` the app's client id and `typ` `id_token+jwt`, and carry `nonce`
  and `auth_time`. No Hagane service (gitdb, the registry, LFS) accepts
  one: they take only `typ` JWT, for their own audience.

## Registering an app

An app belongs to the enterprise or to one org.

- **The enterprise's:** its owners (`enterprise.oauthapps.write`), or an
  enterprise bot with the `enterprise:oauth-apps` scope, at
  `/api/v1/enterprises/{enterprise}/oauth-apps`. forge-operator's own bot
  may. Writes need a fresh sign-in (step-up), and a passkey while the
  enterprise requires passkeys.
- **An org's:** its owners (`org.oauthapps.write`), or an org bot with
  `org:oauth-apps`, at `/api/v1/orgs/{org}/oauth-apps`. Writes need a
  fresh sign-in.

```sh
curl -X POST https://hagane.example/api/v1/enterprises/acme/oauth-apps \
  -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name": "Argo CD", "trusted": true,
       "redirect_uris": ["https://argocd.example/auth/callback",
                         "http://localhost:8085/auth/callback"]}'
```

The answer has `client_id`, a UUID, and `client_secret` (`hgoauth_...`).
Hagane shows the secret this once and keeps only its hash:
`POST .../oauth-apps/{client_id}/secret` makes a new one, and the old one
stops working.

- **`name`** is the owner's only app of that name: another is a 409.
- **`redirect_uris`:** 1 to 32 addresses, each `https`, or `http` on
  `127.0.0.1`, `[::1]` or `localhost`. Matched exactly: no wildcards, no
  fragments, and a trailing slash or query makes a different address.
- **`confidential`** (default `true`) gives the app a secret. A public
  app (`false`), such as a CLI, has none and must use PKCE. It can't be
  changed later.
- **`trusted`** skips the consent page: for the enterprise's own tools.
  Only the enterprise's apps may be trusted; an org's always ask.

Deleting an app signs everyone out of it.

## Signing in

1. The app sends the browser to `/login/oauth/authorize` with its
   `client_id`, a registered `redirect_uri`, `scope`, `state` and, as
   OpenID Connect asks, a `nonce`. PKCE (`code_challenge`,
   `code_challenge_method=S256`) is required of public apps and checked
   whenever it's sent.
2. Someone who isn't signed in signs in first, and comes back.
3. An app that isn't trusted, asking for scopes the person hasn't let it
   have, shows the consent page, which names the app, whose it is, where
   it sends them back and what it may have. Letting it in is remembered.
4. For an org's app, the org's single sign-on and IP allowlist apply, and
   the enterprise's IP allowlist applies to every app. Bots and agents
   never sign in to an app, and nor does an admin impersonating someone.
5. The app gets a code, valid 60 seconds and once only, for that app,
   address, PKCE challenge and nonce. A code presented a second time
   revokes what it issued.
6. The app trades it at the token endpoint, with its secret (HTTP Basic,
   or `client_id` and `client_secret` in the form), or, for a public app,
   with its `client_id` and `code_verifier`. It gets an access token
   (`hguser_...`, 1 hour), a refresh token (`hgrefresh_...`, 30 days, a
   year at most) and, with `openid`, an ID token.
7. Each refresh replaces the refresh token. One presented again, after it
   was replaced, revokes the whole chain: someone else had a copy.

An error about the app itself (an unknown `client_id`, an unregistered
`redirect_uri`) is a page in the browser, never a redirect. Other errors
go back to the app as `error=` (RFC 6749), with the `iss` parameter of
RFC 9207. `prompt=none` answers `login_required` or `consent_required`
instead of asking.

## What people see

**Settings › Sessions › Apps** lists the apps a person let in, with their
scopes and last use. Turning one away revokes its tokens, and the app
asks again next time. The app's access tokens aren't among their API
tokens. Approving, refusing and turning away are in the audit log
(`oauth.grant.approved`, `.denied`, `.revoked`), as are the apps'
changes (`oauth.app.created`, `.updated`, `.deleted`,
`.secret.regenerated`).

## Argo CD

Register the app as above, trusted, with Argo CD's callback
`https://<argocd>/auth/callback` (and `http://localhost:8085/auth/callback`
for `argocd login --sso`). Then, in `argocd-cm`:

```yaml
data:
  url: https://argocd.example
  oidc.config: |
    name: Hagane
    issuer: https://hagane.example
    clientID: 3f0c9f9e-6a55-4c38-9d8e-4b0bd4f1d2a1
    clientSecret: $oidc.hagane.clientSecret
    requestedScopes: ["openid", "profile", "email", "groups"]
```

with the secret in `argocd-secret` under `oidc.hagane.clientSecret`. Argo
CD sends PKCE when `enablePKCEAuthentication: true` is set; Hagane takes
it either way for a confidential app.

RBAC, in `argocd-rbac-cm`, matches the `groups` claim:

```yaml
data:
  scopes: "[groups]"
  policy.csv: |
    g, infra:admin, role:admin
    g, infra:readers, role:readonly
```

## Not yet

- **Woodpecker** is untried against it. It needs Gitea's API for repos
  and statuses too, beyond signing in.
- **Gitea's app endpoints** (`/api/v1/user/applications/oauth2`) aren't
  served: register apps with Hagane's own API.
- **Secret scanning** doesn't know `hgoauth_` client secrets yet.
- **Settings pages** for apps are API only; people's own list is in
  Sessions.
