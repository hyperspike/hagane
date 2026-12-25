// Who is signed in: GET /user once per page load (401 means no one), and
// sign-in and sign-out, which are the server's /login/{idp} and /logout,
// not part of the API.
import { reactive } from "vue";
import { api } from "@/api/client";
import type { AuthenticatedUser } from "@/api/types";
import { ApiError, call } from "./load";
import { safeReturnTo } from "./returnto";

export const session = reactive({
  /** undefined until known; null when no one is signed in. */
  user: undefined as AuthenticatedUser | null | undefined,
  error: undefined as ApiError | undefined,
});

let started: Promise<void> | undefined;

export function loadSession(): Promise<void> {
  started ??= call(api.GET("/user"))
    .then((u) => {
      session.user = u;
    })
    .catch((e: unknown) => {
      session.user = null;
      if (!(e instanceof ApiError && e.status === 401)) session.error = e instanceof ApiError ? e : new ApiError(0, undefined);
    });
  return started;
}

/** Where a provider's button goes: the server's sign-in, then back here. */
export function signInURL(providerURL: string, returnTo: string): string {
  return `${providerURL}?${new URLSearchParams({ return_to: safeReturnTo(returnTo) })}`;
}

export async function signOut(): Promise<void> {
  const res = await fetch("/logout", { method: "POST", credentials: "same-origin" });
  // Signed out here; a SAML session's provider may sign it out there too,
  // and then sends the browser back home.
  const next = res.status === 200 ? await res.json().then((b: { redirect?: string }) => b.redirect, () => undefined) : undefined;
  // A full load drops every cached answer that was the signed-in user's.
  window.location.assign(next && /^https:\/\//.test(next) ? next : "/");
}
