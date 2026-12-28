// Passkeys (docs/design/passkey-admin-approval.md): WebAuthn's JSON as
// Hagane sends it (go-webauthn's, binary fields base64url) to and from what
// navigator.credentials wants, without depending on the browser's own
// parseRequestOptionsFromJSON and toJSON, which not every browser has.

export function fromB64url(s: string): ArrayBuffer {
  const b = atob(s.replace(/-/g, "+").replace(/_/g, "/") + "===".slice((s.length + 3) % 4));
  const out = new Uint8Array(b.length);
  for (let i = 0; i < b.length; i++) out[i] = b.charCodeAt(i);
  return out.buffer;
}

export function toB64url(buf: ArrayBuffer | ArrayBufferView): string {
  const bytes = buf instanceof ArrayBuffer ? new Uint8Array(buf) : new Uint8Array(buf.buffer, buf.byteOffset, buf.byteLength);
  let s = "";
  for (const b of bytes) s += String.fromCharCode(b);
  return btoa(s).replace(/\+/g, "-").replace(/\//g, "_").replace(/=+$/, "");
}

type Json = Record<string, unknown>;

interface DescriptorJSON {
  id: string;
  type: string;
  transports?: string[];
}

function descriptors(list: unknown): PublicKeyCredentialDescriptor[] | undefined {
  if (!Array.isArray(list)) return undefined;
  return (list as DescriptorJSON[]).map((d) => ({
    id: fromB64url(d.id),
    type: "public-key",
    ...(d.transports ? { transports: d.transports as AuthenticatorTransport[] } : {}),
  }));
}

/** The publicKey of a check's options, for navigator.credentials.get. */
export function requestOptions(options: Json): PublicKeyCredentialRequestOptions {
  const pk = (options.publicKey ?? options) as Json;
  return {
    ...(pk as object),
    challenge: fromB64url(pk.challenge as string),
    allowCredentials: descriptors(pk.allowCredentials),
  } as PublicKeyCredentialRequestOptions;
}

/** The publicKey of a registration's options, for navigator.credentials.create. */
export function creationOptions(options: Json): PublicKeyCredentialCreationOptions {
  const pk = (options.publicKey ?? options) as Json;
  const user = pk.user as Json;
  return {
    ...(pk as object),
    challenge: fromB64url(pk.challenge as string),
    user: { ...(user as object), id: fromB64url(user.id as string) },
    excludeCredentials: descriptors(pk.excludeCredentials),
  } as PublicKeyCredentialCreationOptions;
}

/** A credential the browser made or used, as JSON for Hagane. */
export function credentialJSON(c: PublicKeyCredential): Json {
  const r = c.response as AuthenticatorResponse & Partial<AuthenticatorAssertionResponse & AuthenticatorAttestationResponse>;
  const response: Json = { clientDataJSON: toB64url(r.clientDataJSON) };
  if (r.authenticatorData) response.authenticatorData = toB64url(r.authenticatorData);
  if (r.signature) response.signature = toB64url(r.signature);
  if (r.userHandle) response.userHandle = toB64url(r.userHandle);
  if (r.attestationObject) response.attestationObject = toB64url(r.attestationObject);
  if (typeof r.getTransports === "function") response.transports = r.getTransports();
  return {
    id: c.id,
    rawId: toB64url(c.rawId),
    type: c.type,
    response,
    clientExtensionResults: c.getClientExtensionResults?.() ?? {},
    ...(c.authenticatorAttachment ? { authenticatorAttachment: c.authenticatorAttachment } : {}),
  };
}

/** Whether this browser can use passkeys at all. */
export const passkeysSupported = () => typeof window !== "undefined" && typeof window.PublicKeyCredential === "function";

/** Words for what a refused operation was, from its operationId. */
export function describeOperation(op: string): string {
  const words = op.replace(/([A-Z])/g, " $1").toLowerCase().trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}
