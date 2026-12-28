// Asking again (docs/design/passkey-admin-approval.md §2): an openapi-fetch
// middleware that, when a write is refused 403 passkey_required with a
// check, shows the passkey dialog, and once the check is answered (and, for
// a two-person operation, approved) repeats the request unchanged with
// Passkey-Check. Step-up at the IdP (sec-stepup's step_up_required) is
// stepupState.ts's middleware, which sees what this one repeats, so a
// request that needs both runs them in turn (§7). An operation a fresh
// sign-in also allows names it in sign_in, which the dialog offers too.
import type { Middleware } from "openapi-fetch";
import { reactive } from "vue";
import type { components } from "@/api/schema";
import { stepUpURL } from "./stepup";

type Challenge = components["schemas"]["PasskeyChallenge"];

/** What the dialog shows, and how it answers the middleware. */
export const prompt = reactive({
  open: false,
  challenge: undefined as Challenge | undefined,
  detail: "",
  /** Where to sign in again instead, with return_to, when that would do. */
  signIn: undefined as string | undefined,
  resolve: undefined as ((checkId: string | null) => void) | undefined,
});

/** Shows the dialog for a challenge: the check's id once it may be used,
 * or null when the person gave up (or there was no check to answer). */
export function askPasskey(challenge: Challenge, detail: string, signIn?: string): Promise<string | null> {
  prompt.resolve?.(null);
  return new Promise((resolve) => {
    Object.assign(prompt, { open: true, challenge, detail, signIn, resolve });
  });
}

/** The dialog's answer. */
export function closePasskey(checkId: string | null) {
  const r = prompt.resolve;
  Object.assign(prompt, { open: false, challenge: undefined, detail: "", signIn: undefined, resolve: undefined });
  r?.(checkId);
}

const copies = new Map<string, Request>();

export const reauth: Middleware = {
  onRequest({ request, id }) {
    if (request.method !== "GET" && request.method !== "HEAD") copies.set(id, request.clone());
    return undefined;
  },
  async onResponse({ response, id }) {
    const copy = copies.get(id);
    copies.delete(id);
    if (response.status !== 403 || !copy) return undefined;
    const problem = await response
      .clone()
      .json()
      .catch(() => undefined);
    if (!problem || problem.code !== "passkey_required" || !problem.passkey) return undefined;
    const to = typeof problem.sign_in === "string" && /^\/login\/[A-Za-z0-9._-]+\/step-up$/.test(problem.sign_in) ? problem.sign_in : undefined;
    const here = window.location.pathname + window.location.search + window.location.hash;
    const check = await askPasskey(problem.passkey as Challenge, String(problem.detail ?? ""), to && stepUpURL(to, here));
    if (!check) return undefined;
    const headers = new Headers(copy.headers);
    headers.set("Passkey-Check", check);
    return fetch(new Request(copy, { headers }));
  },
};
