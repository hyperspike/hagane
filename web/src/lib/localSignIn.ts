// Local accounts' ceremonies (docs/design/local-accounts.md §3, §6), with
// the server's sign-in, which isn't part of the API: a passkey sign-in or
// step-up, a password one (with a TOTP code), and enrolling with an
// invitation, with a passkey or with a password and an authenticator app. Each is two posts; the second
// ends in a redirect (the session cookie set), which fetch is told not to
// follow: the page then goes where it was going. A refusal is the
// server's text.
import { creationOptions, credentialJSON, requestOptions } from "@/lib/passkeys";

async function post(path: string, body: unknown, redirect: RequestRedirect = "follow"): Promise<Response> {
  return fetch(path, {
    method: "POST",
    credentials: "same-origin",
    redirect,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}

async function refused(r: Response): Promise<Error> {
  const text = (await r.text().catch(() => "")).trim();
  return new Error(text || `The server answered ${r.status}.`);
}

/** Whether a ceremony's last post ended in its redirect. */
function redirected(r: Response): boolean {
  return r.type === "opaqueredirect" || (r.status >= 300 && r.status < 400);
}

/** Signs in (or, with stepUp, steps this session up) at provider with a passkey; where to go next. */
export async function passkeySignIn(provider: string, returnTo: string, stepUp: boolean): Promise<string> {
  const begin = await post(`/login/${provider}/passkey/options`, { step_up: stepUp, return_to: returnTo });
  if (!begin.ok) throw await refused(begin);
  const { options } = (await begin.json()) as { options: Record<string, unknown> };
  const cred = (await navigator.credentials.get({ publicKey: requestOptions(options) })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was used.");
  const done = await post(`/login/${provider}/passkey`, { credential: credentialJSON(cred) }, "manual");
  if (!redirected(done)) throw await refused(done);
  return returnTo;
}

export interface LocalInvitation {
  login: string;
  name: string;
  owner: boolean;
  reset: boolean;
  expires_at: string;
  options: Record<string, unknown>;
  /** Whether it may sign in with a password and an authenticator app instead (not an owner, where the enterprise allows it). */
  password: boolean;
}

/** Whose invitation token is, and the options to make its passkey with. */
export async function readInvitation(provider: string, token: string): Promise<LocalInvitation> {
  const r = await post(`/login/${provider}/invitation`, { token });
  if (!r.ok) throw await refused(r);
  return (await r.json()) as LocalInvitation;
}

/** Makes the invitation's passkey and enrols with it: signed in after. */
export async function enrol(provider: string, token: string, inv: LocalInvitation, name: string): Promise<void> {
  const cred = (await navigator.credentials.create({ publicKey: creationOptions(inv.options) })) as PublicKeyCredential | null;
  if (!cred) throw new Error("No passkey was made.");
  const done = await post(`/login/${provider}/invitation/enrol`, { token, name, credential: credentialJSON(cred) }, "manual");
  if (!redirected(done)) throw await refused(done);
}

/** Signs in (or steps up) at provider with a password and a TOTP or recovery code; where to go next. */
export async function passwordSignIn(
  provider: string,
  login: string,
  password: string,
  code: string,
  returnTo: string,
  stepUp: boolean,
): Promise<string> {
  const done = await post(`/login/${provider}/password`, { login, password, code, step_up: stepUp, return_to: returnTo }, "manual");
  if (!redirected(done)) throw await refused(done);
  return returnTo;
}

export interface TotpSetup {
  secret: string;
  uri: string;
  qr: string[];
}

/** Begins the authenticator app an invitation's account will sign in with. */
export async function beginInvitationTotp(provider: string, token: string): Promise<TotpSetup> {
  const r = await post(`/login/${provider}/invitation/totp`, { token });
  if (!r.ok) throw await refused(r);
  return (await r.json()) as TotpSetup;
}

/** Enrols with a password and the app's first code: signed in after, with the account's recovery codes. */
export async function enrolPassword(provider: string, token: string, password: string, code: string): Promise<string[]> {
  const r = await post(`/login/${provider}/invitation/enrol-password`, { token, password, code });
  if (!r.ok) throw await refused(r);
  return ((await r.json()) as { recovery_codes: string[] }).recovery_codes;
}
