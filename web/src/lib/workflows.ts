// A workflow's "Run workflow" form: its workflow_dispatch inputs as form
// values, and back as the strings dispatchWorkflow takes (booleans as
// "true" or "false").
import type { components } from "../api/schema";

export type WorkflowInput = components["schemas"]["WorkflowInput"];
export type InputValue = string | boolean;

// The form's starting values: each input's default, a boolean's as a
// checkbox, a choice's first option when it has no default.
export function initial(inputs: WorkflowInput[]): Record<string, InputValue> {
  const v: Record<string, InputValue> = {};
  for (const i of inputs) {
    if (i.type === "boolean") v[i.name] = i.default === "true";
    else if (i.type === "choice") v[i.name] = i.default ?? i.options?.[0] ?? "";
    else v[i.name] = i.default ?? "";
  }
  return v;
}

// What's wrong with the values, by input, before sending them; the server
// checks too.
export function problems(inputs: WorkflowInput[], v: Record<string, InputValue>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const i of inputs) {
    const x = v[i.name];
    if (i.type === "boolean") continue;
    const s = typeof x === "string" ? x.trim() : "";
    if (!s) {
      if (i.required) out[i.name] = "Required.";
      continue;
    }
    if (i.type === "number" && !Number.isFinite(Number(s))) out[i.name] = "Must be a number.";
    if (i.type === "choice" && i.options && !i.options.includes(s)) out[i.name] = `Must be one of ${i.options.join(", ")}.`;
  }
  return out;
}

// The dispatch's inputs: every boolean, and every other input that has a
// value (an empty one is left out, so its default applies).
export function body(inputs: WorkflowInput[], v: Record<string, InputValue>): Record<string, string> {
  const out: Record<string, string> = {};
  for (const i of inputs) {
    const x = v[i.name];
    if (i.type === "boolean") out[i.name] = x === true ? "true" : "false";
    else if (typeof x === "string" && x.trim()) out[i.name] = x.trim();
  }
  return out;
}

// A cron schedule in words, for the common shapes; the expression otherwise.
export function cronWords(cron: string): string {
  const f = cron.trim().split(/\s+/);
  if (f.length !== 5) return cron;
  const [m, h, dom, mon, dow] = f as [string, string, string, string, string];
  const num = (s: string) => /^\d+$/.test(s);
  const at = num(m) && num(h) ? `${h.padStart(2, "0")}:${m.padStart(2, "0")} UTC` : "";
  const DAYS = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"];
  if (dom === "*" && mon === "*") {
    if (at && dow === "*") return `Every day at ${at}`;
    if (at && dow === "1-5") return `Weekdays at ${at}`;
    if (at && num(dow) && Number(dow) <= 7) return `Every ${DAYS[Number(dow) % 7]} at ${at}`;
    if (dow === "*" && h === "*" && num(m)) return m === "0" ? "Every hour" : `Every hour at :${m.padStart(2, "0")}`;
    const hours = /^\*\/(\d+)$/.exec(h);
    if (hours && num(m) && (dow === "*" || dow === "1-5")) return `Every ${hours[1]} hours at :${m.padStart(2, "0")}${dow === "1-5" ? " on weekdays" : ""} (UTC)`;
    const step = /^\*\/(\d+)$/.exec(m);
    if (dow === "*" && h === "*" && step) return `Every ${step[1]} minutes`;
  }
  return cron;
}
