# The rest of SAML, and SSH certificates (roadmap #15)

SAML sign-in landed SP-initiated only (00120, `internal/login/saml.go`): Hagane sends an unsigned AuthnRequest and takes a signed Response by HTTP-POST. An IdP admin's first tries are an encrypted assertion, a tile on their IdP's portal (IdP-initiated sign-in), and signing out everywhere at once (single logout). Each of those fails today. SSH certificates fail too: gitdb checks them against a trusted CA (`internal/sshserver`), but Hagane never gives it one.

Status: both slices are built: slice 1 (00178), and slice 2 (00179, with gitdb's AddSSHCA and DisableSSHCA admin RPCs).

## Slices

1. **SAML** (00178): the service provider's own key, encrypted assertions, IdP-initiated sign-in, and single logout both ways. Hagane only.
2. **SSH certificates**: trusted CAs for an enterprise, which Hagane hands to gitdb, and certificates acting as their user. This needs gitdb's gRPC admin API to take a CA, so it spans both repos. It has its own design section below, to be built after slice 1.

## Slice 1: SAML

### Decisions

1. **The service provider's key.** Each SAML provider gets its own RSA-2048 key and a self-signed certificate valid for 10 years, made on its first use (a sign-in, or its metadata fetched). The private key is sealed with `secrets.Sealer` (OpenBao Transit in production, the key file in development), with the provider's id as additional data, so a sealed key can't be moved to another provider. Hagane's metadata publishes the certificate for both signing and encryption. Without a secret store there's no key: the provider works as before, with unsigned requests and no encrypted assertions, and an IdP that wants signed requests is refused when it's set up. One per provider, not one per instance: an enterprise's IdP shouldn't be able to decrypt another enterprise's assertions, and rotating one provider's key doesn't touch another.
2. **Rotation.** `rotateSamlKey` (enterprise.idps.write) makes a new key the current one. The previous key keeps decrypting, and stays in the metadata, for 7 days, so the IdP can be given the new certificate without a gap. Then it's dropped.
3. **Encrypted assertions** are taken whenever the IdP encrypts to Hagane's certificate: the assertion, its NameID and its attributes. Unencrypted ones still are, unless the provider sets `require_encrypted_assertions`. An assertion encrypted with a CBC cipher must come in a signed Response (the library's `RequireSignedResponseForCBC`): unauthenticated CBC ciphertext is what XML Encryption's padding-oracle attacks need. AES-GCM needs nothing more.
4. **IdP-initiated sign-in is off unless a provider turns it on** (`allow_idp_initiated`). An unsolicited Response has no state to tie it to the browser, so it allows login CSRF: an attacker can sign a victim in as the attacker. That's why GitHub and GitLab, like most service providers, offer it as an opt-in. When it's on:
   - the ACS takes a Response with no InResponseTo and no state cookie; everything else is checked as for an SP-initiated one (signature, audience, destination, validity, and each assertion signs in once);
   - RelayState, if it's a path on Hagane (`/…`, not `//…`), is where the browser goes after; anything else is ignored;
   - the sign-in's audit record says it was IdP-initiated.
5. **Single logout, both ways, when the IdP's metadata has a SingleLogoutService.** Without one, signing out is local, as today.
   - **Hagane first:** signing out of a session that a SAML provider signed in (`POST /logout`) answers `{"redirect": …}` rather than 204, and the SPA sends the browser to the IdP with a signed LogoutRequest, naming the NameID and SessionIndex it signed in with. The IdP's LogoutResponse comes back to `/login/{slug}/saml/slo`, is checked (signed, and answering that request), and the browser lands on the signed-out page. A missing or failed answer still leaves the session signed out: Hagane signs out first, then asks.
   - **IdP first:** a LogoutRequest from the IdP, by HTTP-Redirect or HTTP-POST, must be signed by a certificate in its metadata. It ends every session of that provider for that NameID, only those with its SessionIndex when it names any, and Hagane answers with a signed LogoutResponse. It's audited as each session's end, with the reason `saml_logout`.
   - Each SAML session keeps its NameID (as the external identity's subject already has it) and SessionIndex, so a logout can find it.
6. **The SP's own requests are signed** once it has a key: AuthnRequests and LogoutRequests, RSA-SHA256. IdPs that ask for signed requests (`WantAuthnRequestsSigned`) then work, and ones that don't ignore it.
7. **Settings and API.** `saml_allow_idp_initiated` and `saml_require_encrypted_assertions` are set when a provider is created or changed, with enterprise.idps.write, audited as its other settings are. `rotateEnterpriseIdpSamlKey` rotates the key (audited `idp.samlkey.rotated`). A provider's `saml` shows both settings, Hagane's and the IdP's single logout URLs, and Hagane's certificates with their fingerprints, PEM and, for one rotated out, when it retires. The provider's page shows the same, with a rotate button.

### Not yet

- Artifact binding (`SAMLart`): rare, and it needs a back channel to the IdP.
- Signed metadata from Hagane, and fetching the IdP's metadata from a URL on a schedule: metadata is pasted, as now.
- Back-channel (SOAP) logout.

## Slice 2: SSH certificates

1. **Trusted CAs per enterprise.** Those with `enterprise.security.write` trust an SSH user-certificate authority: a name, its public key, and optionally the orgs it's limited to. Hagane registers each with gitdb, site-wide, through the new `AddSSHCA` admin RPC. gitdb checks a certificate as it always has (signature, validity with clock skew, `source-address` honoured, `force-command` refused, principal, revocations), and now names the CA's fingerprint as the check's subject (`ssh_ca:SHA256:…`). Hagane decides the rest.
2. **Principals are logins.** A certificate's valid principals name Hagane logins (gitdb's user names). Hagane refuses one that names a bot or an agent, a person of another enterprise, or a repo outside the CA's orgs; then the person's own check follows.
3. **A certificate acts as its user,** as their own SSH key would: the same permissions, IP allowlists and rulesets. There's no key to freeze: removing the CA, or the person's access, is how it stops.
4. **Removing a CA is final.** It stops at once: Hagane refuses its certificates and tells gitdb to drop cached answers, and gitdb disables it (`DisableSSHCA`). Its key can't be trusted again, by any enterprise, because a removed CA is most likely a compromised one. Make a new CA instead.
5. **One enterprise per CA key**, since gitdb's issuers are unique by fingerprint.

### Not yet

- Revoking one certificate by serial or key ID from Hagane (gitdb has it; short-lived certificates make it rarely needed).
- Naming the certificate's key ID and serial in Hagane's audit records: gitdb's audit and access logs have them.
