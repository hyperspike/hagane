// What a commit's checks say, in words, icons and colours.
import type { CheckRun, CombinedStatus, StatusState } from "../api/types";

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

/** A check run in words: its conclusion once completed, else its status. */
export function runWords(r: CheckRun): string {
  if (r.status !== "completed") return r.status === "queued" ? "Queued" : "In progress";
  const c = r.conclusion ?? "neutral";
  return { success: "Passed", failure: "Failed", neutral: "Neutral", cancelled: "Cancelled", skipped: "Skipped", timed_out: "Timed out",
    action_required: "Action required" }[c];
}

/** A check run as its commit status shows it. */
export function runState(r: CheckRun): StatusState {
  if (r.status !== "completed") return "pending";
  switch (r.conclusion) {
    case "success": case "neutral": case "skipped": return "success";
    case "cancelled": return "error";
    default: return "failure";
  }
}

export const levelIcon = { failure: "x-circle-fill", warning: "alert", notice: "info" } as const;
export const levelClass = { failure: "text-danger", warning: "text-attention", notice: "secondary" } as const;
export const levelWords = { failure: "Failure", warning: "Warning", notice: "Notice" } as const;

/** A share as a whole percent, floored so 99.9% isn't 100%; none of none is "–". */
export function percent(covered: number, lines: number): string {
  if (!lines) return "–";
  return `${Math.floor((covered / lines) * 1000) / 10}%`;
}

/** What a test report counted, in words: "12 tests: 1 failed, 2 skipped". */
export function testWords(t: { total: number; failed: number; errored: number; skipped: number }): string {
  const rest = [
    [t.failed, "failed"],
    [t.errored, "errored"],
    [t.skipped, "skipped"],
  ]
    .filter(([n]) => n)
    .map(([n, w]) => `${n} ${w}`);
  const all = `${t.total} test${t.total === 1 ? "" : "s"}`;
  return rest.length ? `${all}: ${rest.join(", ")}` : t.total ? `${all}, all passed` : all;
}

export const reportFormat: Record<string, string> = { junit: "JUnit", cobertura: "Cobertura", lcov: "LCOV", go: "Go coverage" };
