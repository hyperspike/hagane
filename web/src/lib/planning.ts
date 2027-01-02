// Issue types and issue fields: their colours, how a value reads, and the
// fields that apply to an issue of a type.
import type { IssueField, IssueFieldValue, IssueType, IssueTypeColor } from "@/api/types";

export const COLORS: Record<IssueTypeColor, string> = {
  gray: "#6e7781",
  blue: "#0969da",
  green: "#1a7f37",
  yellow: "#9a6700",
  orange: "#bc4c00",
  red: "#cf222e",
  pink: "#bf3989",
  purple: "#8250df",
};
export const COLOR_NAMES = Object.keys(COLORS) as IssueTypeColor[];

export const KINDS: Record<IssueField["data_type"], string> = {
  text: "Text",
  number: "Number",
  date: "Date",
  single_select: "Single select",
};

/** The fields an issue of type t may have: those for every type or for t. */
export const fieldsFor = (fields: IssueField[], t?: IssueType | null) =>
  fields.filter((f) => f.is_enabled && (!f.type_ids.length || (!!t && f.type_ids.includes(t.id))));

/** A value as it reads: a select's option name, a number or a date. */
export function shown(v: IssueFieldValue | undefined): string {
  if (!v || v.value === null || v.value === undefined) return "";
  if (v.single_select_option) return v.single_select_option.name;
  return String(v.value);
}

/** What a form's input holds, as the API takes it: "" clears. */
export function parsed(f: IssueField, raw: string): string | number | null {
  const s = raw.trim();
  if (!s) return null;
  return f.data_type === "number" ? Number(s) : s;
}
