// An issue form's answers, and the Markdown they become. The body reads as
// GitHub's does: a heading per question, then its answer.
import type { components } from "@/api/schema";

export type Field = components["schemas"]["TemplateField"];
/** A text, a dropdown's options, or the boxes ticked; a markdown element has none. */
export type Answer = string | string[];

export const start = (f: Field): Answer =>
  f.type === "checkboxes" || (f.type === "dropdown" && f.multiple) ? (f.default ? [f.default] : []) : f.type === "dropdown" ? (f.default ?? "") : (f.value ?? "");

/** The first question that must be answered and isn't, by its label. */
export function missing(fields: Field[], answers: Answer[]): string | undefined {
  for (const [i, f] of fields.entries()) {
    if (f.type === "markdown") continue;
    const a = answers[i] ?? "";
    if (f.type === "checkboxes") {
      const box = (f.options ?? []).find((o) => o.required && !a.includes(o.label));
      if (box) return box.label;
      if (!f.required || a.length) continue;
      return f.label;
    }
    if (f.required && !(typeof a === "string" ? a.trim() : a.length)) return f.label;
  }
  return undefined;
}

/** s in a code fence longer than any inside it. */
function fence(s: string, lang: string): string {
  const longest = Math.max(2, ...(s.match(/`+/g) ?? []).map((m) => m.length));
  const f = "`".repeat(longest + 1);
  return `${f}${lang}\n${s}\n${f}`;
}

export function compose(fields: Field[], answers: Answer[]): string {
  const out: string[] = [];
  for (const [i, f] of fields.entries()) {
    if (f.type === "markdown") continue;
    const a = answers[i] ?? "";
    let text: string;
    if (f.type === "checkboxes") text = (f.options ?? []).map((o) => `- [${a.includes(o.label) ? "x" : " "}] ${o.label}`).join("\n");
    else if (typeof a !== "string") text = a.join(", ");
    else text = a.trim() && f.render ? fence(a.replace(/\s+$/, ""), f.render) : a.trim();
    out.push(`### ${f.label ?? ""}\n\n${text || "_No response_"}`);
  }
  return out.join("\n\n");
}
