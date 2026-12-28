// Step-up at the IdP (docs/design/step-up-ssf-dbsc.md §1): a risky action,
// or any write of a session Hagane or the IdP marked, answers 403
// step_up_required, naming where to sign in again. stepupState.ts watches
// every API answer for it; StepUpDialog.vue offers to sign in again and
// come back to the page.

/** The step-up path a problem names, if it is one: only /login/{slug}/step-up on this host. */
export function stepUpTarget(problem: { code?: string; sign_in?: string } | undefined): string | undefined {
  const to = problem?.code === "step_up_required" ? problem.sign_in : undefined;
  return to && /^\/login\/[A-Za-z0-9._-]+\/step-up$/.test(to) ? to : undefined;
}

/** Where to go to sign in again, then come back to here (a path on this site). */
export function stepUpURL(target: string, here: string): string {
  const back = here.startsWith("/") && !here.startsWith("//") && !here.startsWith("/\\") && !/[\r\n]/.test(here) ? here : "/";
  return `${target}?${new URLSearchParams({ return_to: back })}`;
}
