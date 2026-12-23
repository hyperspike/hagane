// Workflow runs and jobs in words and icons.
import type { IconName } from "@/icons.gen";

export type RunStatus = "waiting" | "queued" | "running" | "success" | "failure" | "cancelled" | "skipped";
export type JobStatus = RunStatus | "blocked";

export const statusIcon: Record<JobStatus, IconName> = {
  waiting: "clock",
  queued: "circle",
  blocked: "circle",
  running: "dot-fill",
  success: "check-circle-fill",
  failure: "x-circle-fill",
  cancelled: "stop",
  skipped: "skip-fill",
};
export const statusClass: Record<JobStatus, string> = {
  waiting: "text-attention",
  queued: "text-attention",
  blocked: "muted",
  running: "text-attention running",
  success: "text-success",
  failure: "text-danger",
  cancelled: "muted",
  skipped: "muted",
};
export const statusWords: Record<JobStatus, string> = {
  waiting: "Awaiting approval",
  queued: "Queued",
  blocked: "Waiting",
  running: "In progress",
  success: "Success",
  failure: "Failure",
  cancelled: "Cancelled",
  skipped: "Skipped",
};
export const finished = (s: string) => s === "success" || s === "failure" || s === "cancelled" || s === "skipped";

const events: Record<string, string> = { push: "Push", pull_request: "Pull request", pull_request_target: "Pull request", merge_group: "Merge queue", workflow_dispatch: "Manual", schedule: "Schedule" };
export const eventWords = (e: string) => events[e] ?? e;

/** refs/heads/main → main; refs/tags/v1 → v1; refs/pull/3/head → #3. */
export function refWords(ref: string): { text: string; pull?: number; branch?: string } {
  const pull = ref.match(/^refs\/pull\/(\d+)\//);
  if (pull) return { text: `#${pull[1]}`, pull: Number(pull[1]) };
  if (ref.startsWith("refs/heads/")) return { text: ref.slice(11), branch: ref.slice(11) };
  if (ref.startsWith("refs/tags/")) return { text: ref.slice(10) };
  return { text: ref };
}

/** 1m 30s, 45s, 2h 5m. */
export function duration(from?: string, to?: string, now = Date.now()): string {
  if (!from) return "";
  const s = Math.max(0, Math.round(((to ? Date.parse(to) : now) - Date.parse(from)) / 1000));
  if (s < 60) return `${s}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`;
  return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`;
}

/** .github/workflows/ci.yml → ci.yml */
// A run's workflow: a path of the repo's own (.github/workflows/ci.yml), or
// a required workflow's OWNER/REPO/PATH@REF.
const REQUIRED = /^([^/]+\/[^/]+)\/(.+)@([^@]+)$/;
export const workflowFile = (w: string) => {
  const m = REQUIRED.exec(w);
  return m && !w.startsWith(".") ? `${m[2]!.split("/").pop()} (required, from ${m[1]})` : (w.split("/").pop() ?? w);
};
