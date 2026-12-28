// Agent tasks (docs/design/agent-tasks.md): costs are in millionths of a
// dollar, and a task's state reads as a word, an icon and a tone.

/** A cost in millionths of a dollar, as dollars: $0.42, $12.30, $0.0005. */
export function dollars(millionths: number): string {
  const d = millionths / 1_000_000;
  if (d !== 0 && Math.abs(d) < 0.01) return `$${d.toFixed(6).replace(/0+$/, "")}`;
  return `$${d.toLocaleString("en-US", { minimumFractionDigits: 2, maximumFractionDigits: 2 })}`;
}

/** Dollars typed in ("12.5", "$0.25", "") as millionths; "" is 0. NaN when it isn't a sum. */
export function parseDollars(s: string): number {
  const t = s.trim().replace(/^\$/, "").replace(/,/g, "");
  if (t === "") return 0;
  if (!/^\d+(\.\d{1,6})?$/.test(t)) return NaN;
  const [whole, frac = ""] = t.split(".");
  return Number(whole) * 1_000_000 + Number(frac.padEnd(6, "0"));
}

/** Millionths as dollars to edit: "" for none (0). */
export const dollarsInput = (millionths: number) => (millionths ? String(millionths / 1_000_000) : "");

export type TaskState = "queued" | "held" | "running" | "succeeded" | "failed" | "cancelled";

export const STATES: Record<TaskState, { label: string; icon: "clock" | "skip" | "sync" | "check-circle-fill" | "x-circle-fill" | "circle-slash"; tone: string }> = {
  queued: { label: "Queued", icon: "clock", tone: "secondary" },
  held: { label: "Held", icon: "skip", tone: "text-attention" },
  running: { label: "Running", icon: "sync", tone: "" },
  succeeded: { label: "Succeeded", icon: "check-circle-fill", tone: "text-success" },
  failed: { label: "Failed", icon: "x-circle-fill", tone: "text-danger" },
  cancelled: { label: "Cancelled", icon: "circle-slash", tone: "secondary" },
};

/** Whether a task in s may still be cancelled. */
export const open = (s: string) => s === "queued" || s === "held" || s === "running";

/** Why a task is held, or ended as it did, in words; the agent's own summary as it is. */
export function reasonText(state: string, reason: string): string {
  if (state === "held") return reason === "budget" ? "Held: a monthly budget is spent. It starts when the month turns or the budget is raised." : "Held: as many tasks as may run at once are active. It starts when one ends.";
  switch (reason) {
    case "budget":
      return "Ended: its usage went over its cap or a monthly budget.";
    case "model":
      return "Ended: it reported using a model its allowlist doesn't hold.";
    case "timeout":
      return "Ended: nobody claimed it in a day, or its token ran out.";
    case "unassigned":
      return "Cancelled: the agent was unassigned.";
    case "unlabeled":
      return "Cancelled: the label was taken off.";
    case "no_workflow":
      return "Failed: the repo runs tasks only on Actions, and none of its workflows takes this agent's tasks.";
  }
  return reason;
}

/** How a task was started, as a phrase. */
export const SOURCES: Record<string, string> = { api: "through the API", assignment: "by assigning", mention: "by a mention", label: "by a label", review: "for a pull request ready for review" };

/** An allowlist typed one entry a line (or with commas), as the API takes it. */
export const parseModels = (text: string): string[] =>
  text
    .split(/[\n,]/)
    .map((m) => m.trim())
    .filter((m) => m !== "");

/** An allowlist as typed: one entry a line. */
export const modelsInput = (list: readonly string[] | undefined): string => (list ?? []).join("\n");
