// What a commit's checks say, in words, icons and colours.
import type { CombinedStatus, StatusState } from "../api/types";

export const stateWords: Record<StatusState, string> = {
  success: "Passed",
  failure: "Failed",
  error: "Errored",
  pending: "Pending",
};

export const stateIcon = { success: "check", failure: "x", error: "alert", pending: "dot-fill" } as const;
export const stateClass: Record<StatusState, string> = {
  success: "text-success",
  failure: "text-danger",
  error: "text-danger",
  pending: "text-attention",
};

/** "2 passed, 1 failed": a summary of the checks, worst first. */
export function summary(c: CombinedStatus): string {
  const n: Record<StatusState, number> = { failure: 0, error: 0, pending: 0, success: 0 };
  for (const s of c.statuses) n[s.state]++;
  const words: [StatusState, string][] = [["failure", "failed"], ["error", "errored"], ["pending", "pending"], ["success", "passed"]];
  return words.filter(([k]) => n[k]).map(([k, w]) => `${n[k]} ${w}`).join(", ");
}

/** A status's details link, only if it is a web address. */
export const safeTarget = (url: string) => (/^https?:\/\//i.test(url) ? url : "");
