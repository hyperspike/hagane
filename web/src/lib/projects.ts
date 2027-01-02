// Projects (planning, PL4): the rules the project pages are drawn and
// moved by. Nothing here calls the API: projectCalls.ts does that. A
// reader sees only the items whose issues they can read, so every count
// shown comes from the API's total_count, never from what is loaded.
import type { ProjectField, ProjectItem, ProjectItemValue, ProjectIteration, ProjectView } from "@/api/types";

// ---- columns -------------------------------------------------------------

/** The issue's own columns, as a view's fields name them. */
export const BUILTIN: Record<string, string> = {
  title: "Title",
  assignees: "Assignees",
  labels: "Labels",
  milestone: "Milestone",
  repository: "Repository",
  type: "Type",
  linked_pull_requests: "Linked pull requests",
  parent_issue: "Parent issue",
  sub_issues_progress: "Sub-issue progress",
  reviewers: "Reviewers",
};

/** The issue's columns, in the order a view's menu offers them. */
export const SHOWN_BUILTIN = Object.keys(BUILTIN);

/** An issue field a column can show: the owner's, or one an item carries. */
export interface IssueFieldRef {
  id: string;
  name: string;
  data_type: string;
}

/** An issue field the owner defines, which a cell can set. */
export interface IssueFieldDef extends IssueFieldRef {
  options: { id: string; name: string }[];
}

export type Column =
  | { key: string; name: string; kind: "builtin"; builtin: string }
  | { key: string; name: string; kind: "field"; field: ProjectField }
  | { key: string; name: string; kind: "issue_field"; issueField: IssueFieldRef }
  | { key: string; name: string; kind: "unknown" };

/** A view's columns in its order; a view naming none shows the title, assignees and every field. */
export function columnsOf(keys: string[], fields: ProjectField[], issueFields: IssueFieldRef[]): Column[] {
  const use = keys.length ? keys : ["title", "assignees", ...fields.map((f) => f.id)];
  const out: Column[] = [];
  for (const key of use) out.push(columnOf(key, fields, issueFields));
  // The title is always there, first, as on GitHub.
  if (!out.some((c) => c.key === "title")) out.unshift(columnOf("title", fields, issueFields));
  return out;
}

export function columnOf(key: string, fields: ProjectField[], issueFields: IssueFieldRef[]): Column {
  if (key in BUILTIN) return { key, name: BUILTIN[key]!, kind: "builtin", builtin: key };
  if (key.startsWith("issue_field:")) {
    const id = key.slice("issue_field:".length);
    const f = issueFields.find((x) => x.id === id);
    return f ? { key, name: f.name, kind: "issue_field", issueField: f } : { key, name: "Issue field", kind: "unknown" };
  }
  const f = fields.find((x) => x.id === key);
  return f ? { key, name: f.name, kind: "field", field: f } : { key, name: "Deleted field", kind: "unknown" };
}

/** Every column a view could show, for its menu: the issue's that the API sends, the fields, and issue fields. */
export function allColumns(fields: ProjectField[], issueFields: IssueFieldRef[]): Column[] {
  return [
    ...SHOWN_BUILTIN.map((k) => columnOf(k, fields, issueFields)),
    ...fields.map((f) => columnOf(f.id, fields, issueFields)),
    ...issueFields.map((f) => columnOf(`issue_field:${f.id}`, fields, issueFields)),
  ];
}

/** The issue fields an item list carries, for columns when the owner's can't be listed. */
export function issueFieldsSeen(items: ProjectItem[], known: IssueFieldRef[] = []): IssueFieldRef[] {
  const out = [...known];
  for (const it of items)
    for (const v of it.content?.issue_field_values ?? [])
      if (!out.some((f) => f.id === v.issue_field_id)) out.push({ id: v.issue_field_id, name: v.name, data_type: v.data_type });
  return out;
}

// ---- values --------------------------------------------------------------

export const valueOf = (it: ProjectItem, fieldId: string): ProjectItemValue | undefined => it.fields.find((v) => v.field_id === fieldId);

/** A value as it reads: an option's name, an iteration's title, a number or a date. */
export function shownValue(v: { value: unknown; single_select_option?: { name: string }; iteration?: { title: string } } | undefined): string {
  if (!v || v.value === null || v.value === undefined) return "";
  if (v.single_select_option) return v.single_select_option.name;
  if (v.iteration) return v.iteration.title;
  return String(v.value);
}

/** What an editor's raw text is, as the API takes it: "" clears. */
export function inputValue(kind: string, raw: string): unknown {
  const s = raw.trim();
  if (!s) return null;
  if (kind === "number") {
    const n = Number(s);
    return Number.isFinite(n) ? n : s; // the API refuses what isn't a number, with a message
  }
  return s;
}

/** An editor's starting text: an option's or iteration's id, else the value. */
export function editText(f: ProjectField, v: ProjectItemValue | undefined): string {
  if (!v) return "";
  if (f.data_type === "single_select") return v.single_select_option?.id ?? "";
  if (f.data_type === "iteration") return v.iteration?.id ?? "";
  return v.value === null || v.value === undefined ? "" : String(v.value);
}

/** An item's title, for a draft or an issue. */
export const itemTitle = (it: ProjectItem) => it.content?.title ?? it.draft?.title ?? "";

/** The text a cell shows, for sorting, grouping and screen readers. */
export function cellText(it: ProjectItem, c: Column): string {
  const i = it.content;
  switch (c.kind) {
    case "field":
      return shownValue(valueOf(it, c.field.id));
    case "issue_field": {
      const v = i?.issue_field_values.find((x) => x.issue_field_id === c.issueField.id);
      return shownValue(v);
    }
    case "unknown":
      return "";
  }
  if (c.builtin === "title") return itemTitle(it);
  if (!i) return "";
  switch (c.builtin) {
    case "assignees":
      return i.assignees.map((a) => a.login).join(", ");
    case "labels":
      return i.labels.map((l) => l.name).join(", ");
    case "milestone":
      return i.milestone ?? "";
    case "repository":
      return `${i.repository.owner}/${i.repository.name}`;
    case "type":
      return i.type ?? "";
    case "linked_pull_requests":
      return (i.linked_pull_requests ?? []).map((p) => `${p.repository}#${p.number}`).join(", ");
    case "parent_issue":
      return i.parent ? `${i.parent.repository}#${i.parent.number} ${i.parent.title}` : "";
    case "sub_issues_progress": {
      const s = i.sub_issues_summary;
      return s && s.total ? `${s.completed} of ${s.total}` : "";
    }
    case "reviewers":
      return (i.reviewers ?? []).map((r) => r.login).join(", ");
  }
  return "";
}

// ---- an item's issue: what of it is edited in place -------------------------

/** The issue's own columns that a cell or the item's details edit, through the issue's API. */
export const ISSUE_EDITS = ["title", "assignees", "labels", "milestone"] as const;
export type IssueEdit = (typeof ISSUE_EDITS)[number];
export const isIssueEdit = (k: string): k is IssueEdit => (ISSUE_EDITS as readonly string[]).includes(k);

/**
 * Whether the reader may change that of the item's issue or pull request,
 * as its viewer_can says of its repo (not the project: a project's writer
 * who can't triage the repo sees these read-only, as on the issue's page).
 * A draft's title is the project's, and isn't this.
 */
export function issueEditable(it: ProjectItem, k: string): boolean {
  const can = it.content?.viewer_can;
  if (!can || !isIssueEdit(k)) return false;
  return k === "title" ? can.edit : can.triage;
}

/** The logins a box of them names that aren't assigned already: split on commas and spaces, an @ dropped, each once. */
export function loginsToAdd(raw: string, have: { login: string }[]): string[] {
  const seen = new Set(have.map((a) => a.login.toLowerCase()));
  const out: string[] = [];
  for (const w of raw.split(/[\s,]+/)) {
    const login = w.replace(/^@/, "");
    if (!login || seen.has(login.toLowerCase())) continue;
    seen.add(login.toLowerCase());
    out.push(login);
  }
  return out;
}

/** The item's milestone among the repo's, which it names only by title: undefined for none, or one no longer open. */
export const milestoneOf = <M extends { title: string }>(title: string | undefined, list: M[]): M | undefined =>
  title ? list.find((m) => m.title === title) : undefined;

// ---- lanes: a board's columns, a table's groups ---------------------------

/** One lane: the items whose field holds value (an option's or iteration's id), or none. */
export interface LaneSpec {
  key: string;
  name: string;
  /** The filter term that lists it, given to the API with the view's. */
  q: string;
  /** What moving an item into it sets: null clears. */
  value: string | null;
  color?: string;
  description?: string;
  /** An iteration's dates, as shown. */
  dates?: string;
}

/** The single_select and iteration fields: what a board's columns, or a table's groups, can be. */
export const laneFields = (fields: ProjectField[]) => fields.filter((f) => f.data_type === "single_select" || f.data_type === "iteration");

/**
 * A field's lanes, "No <field>" first as on GitHub. An iteration field's
 * are its iterations that haven't ended: those that have are completed,
 * and an item of one is found through the filter (iteration:"Iteration 1").
 */
export function lanesOf(f: ProjectField): LaneSpec[] {
  const none: LaneSpec = { key: "none", name: `No ${f.name}`, q: `no:${f.id}`, value: null };
  if (f.data_type === "single_select") {
    return [none, ...f.options.map((o) => ({ key: o.id, name: o.name, q: `${f.id}:${o.id}`, value: o.id, color: o.color, description: o.description }))];
  }
  const its = f.configuration?.iterations ?? [];
  return [none, ...its.map((it) => ({ key: it.id, name: it.title, q: `${f.id}:${it.id}`, value: it.id, dates: iterationDates(it) }))];
}

/**
 * A lane's count, from the API's counts_by answer: the entry of its
 * option or iteration, or the one without an id for "No <field>". A lane
 * the answer doesn't name has none.
 */
export function countFor(counts: { id?: string | undefined; count: number }[], lane: LaneSpec): number {
  const c = lane.value === null ? counts.find((x) => !x.id) : counts.find((x) => x.id === lane.value);
  return c?.count ?? 0;
}

/** The one lane of a layout that isn't split: every item. */
export const ALL_LANE: LaneSpec = { key: "all", name: "", q: "", value: null };

/** The filter a lane's items are asked for with: the terms together, within the API's 1024 characters. */
export function laneQuery(...terms: string[]): string {
  return terms
    .map((t) => t.trim())
    .filter(Boolean)
    .join(" ");
}

/** Items grouped by a column's text, for groups the API can't list apart (assignees, labels and the like). */
export function groupBy(items: ProjectItem[], c: Column): { name: string; items: ProjectItem[] }[] {
  const out: { name: string; items: ProjectItem[] }[] = [];
  for (const it of items) {
    const name = cellText(it, c);
    let g = out.find((x) => x.name === name);
    if (!g) out.push((g = { name, items: [] }));
    g.items.push(it);
  }
  // Those with no value last.
  return [...out.filter((g) => g.name), ...out.filter((g) => !g.name)];
}

// ---- moving ---------------------------------------------------------------

/**
 * Where an item dropped at index `to` of a lane goes, as the API's move
 * says it: after the item that will be before it, or first (null). ids is
 * the lane as shown, the moving item among them or not.
 */
export function afterFor(ids: string[], moving: string, to: number): string | null {
  const rest = ids.filter((id) => id !== moving);
  const k = Math.min(Math.max(to, 0), rest.length);
  return k === 0 ? null : rest[k - 1]!;
}

/** The one write a move makes: the new lane's value, and the place in the view's order when it may change. */
export function moveWrite(o: {
  view?: number | undefined;
  field?: ProjectField | undefined;
  from: LaneSpec;
  to: LaneSpec;
  after: string | null;
  reorder: boolean;
}): { fields?: { field: string; value: string | null }[]; move?: { view?: number; after?: string } } | null {
  const body: { fields?: { field: string; value: string | null }[]; move?: { view?: number; after?: string } } = {};
  if (o.field && o.from.key !== o.to.key) body.fields = [{ field: o.field.id, value: o.to.value }];
  if (o.reorder) body.move = { ...(o.view ? { view: o.view } : {}), ...(o.after ? { after: o.after } : {}) };
  return body.fields || body.move ? body : null;
}

/**
 * A write's values as the API takes them: a value that clears is left
 * out, not sent as null. The API's description has no type for value, so
 * its request check refuses a null (400 "Value is not nullable"); a value
 * left out clears the field just the same.
 */
export function clearsAsAbsent<B extends { fields?: { field: string; value?: unknown }[] | undefined }>(body: B): B {
  if (!body.fields?.some((f) => f.value === null)) return body;
  return { ...body, fields: body.fields.map((f) => (f.value === null ? { field: f.field } : f)) };
}

/** A spot to drop at: a lane and an index in it, counted without the moving item. */
export interface Spot {
  lane: number;
  index: number;
}

/**
 * The spot an arrow key moves a held item to. sizes are the lanes' lengths
 * without the held item. A board moves across lanes with left and right;
 * a table, whose lanes are stacked, runs from one lane's end into the next.
 */
export function step(spot: Spot, key: string, sizes: number[], across: "horizontal" | "vertical"): Spot {
  const clamp = (lane: number, index: number) => ({ lane, index: Math.min(Math.max(index, 0), sizes[lane] ?? 0) });
  const { lane, index } = spot;
  if (across === "horizontal") {
    if (key === "ArrowLeft" && lane > 0) return clamp(lane - 1, index);
    if (key === "ArrowRight" && lane < sizes.length - 1) return clamp(lane + 1, index);
  }
  if (key === "ArrowUp") {
    if (index > 0) return { lane, index: index - 1 };
    if (across === "vertical" && lane > 0) return { lane: lane - 1, index: sizes[lane - 1] ?? 0 };
  }
  if (key === "ArrowDown") {
    if (index < (sizes[lane] ?? 0)) return { lane, index: index + 1 };
    if (across === "vertical" && lane < sizes.length - 1) return { lane: lane + 1, index: 0 };
  }
  if (key === "Home") return { lane, index: 0 };
  if (key === "End") return { lane, index: sizes[lane] ?? 0 };
  return spot;
}

/** Where a pointer at y drops among cards whose middles are mids (top to bottom). */
export const indexAt = (y: number, mids: number[]) => mids.filter((m) => m < y).length;

/** A lane's items with one taken out and put in at index; one from another lane comes in. */
export function placed<T extends { id: string }>(list: T[], item: T, index: number): T[] {
  const rest = list.filter((x) => x.id !== item.id);
  const k = Math.min(Math.max(index, 0), rest.length);
  return [...rest.slice(0, k), item, ...rest.slice(k)];
}

/**
 * Whether a view's order can be changed by moving: not while it is sorted
 * (the sort wins), nor while the filter shown isn't the view's own (the
 * items are in the project's order then, not the view's).
 */
export const canReorder = (v: ProjectView | undefined, filterDirty: boolean) => !!v && !v.sort_by && !filterDirty;

// ---- filters ---------------------------------------------------------------

/** A filter's terms, split at spaces outside quotes, the quotes kept: as the server reads it. */
export function terms(filter: string): string[] {
  const out: string[] = [];
  let cur = "";
  let quoted = false;
  for (const ch of filter) {
    if (ch === '"') quoted = !quoted;
    if (!quoted && /\s/.test(ch)) {
      if (cur) out.push(cur);
      cur = "";
    } else cur += ch;
  }
  if (cur) out.push(cur);
  return out;
}

/** A term's key, lower case, without a leading -; "" for plain words. */
export function termKey(t: string): string {
  const s = t.replace(/^-/, "").replace(/"/g, "");
  const k = s.indexOf(":");
  return k > 0 && k < s.length - 1 ? s.slice(0, k).toLowerCase() : "";
}

/** A value as a filter writes it: quoted when it has a space. */
export const quoted = (v: string) => (/[\s,]/.test(v) ? `"${v.replace(/"/g, "")}"` : v);

/** The filter with every term of key replaced by key:value, or dropped when value is "". */
export function withTerm(filter: string, key: string, value: string): string {
  const k = key.toLowerCase();
  const kept = terms(filter).filter((t) => termKey(t) !== k || t.startsWith("-"));
  if (value) kept.push(`${quoted(key)}:${quoted(value)}`);
  return kept.join(" ");
}

/** The filter's value for key, unquoted, or "". */
export function termValue(filter: string, key: string): string {
  const t = terms(filter).find((x) => !x.startsWith("-") && termKey(x) === key.toLowerCase());
  if (!t) return "";
  const s = t.replace(/"/g, "");
  return s.slice(s.indexOf(":") + 1);
}

// ---- dates and iterations -----------------------------------------------------

const DAY = 86_400_000;

/** A YYYY-MM-DD date as days since 1970, in UTC, so that no time zone moves it. */
export function dayNumber(d: string): number {
  const [y, m, dd] = d.split("-").map(Number);
  return Math.round(Date.UTC(y!, m! - 1, dd!) / DAY);
}

/** Days since 1970 as YYYY-MM-DD. */
export const dateOf = (n: number) => new Date(n * DAY).toISOString().slice(0, 10);

export const addDays = (d: string, n: number) => dateOf(dayNumber(d) + n);

/** Today, in the person's own time zone, as YYYY-MM-DD. */
export function today(now = new Date()): string {
  const p = (n: number) => String(n).padStart(2, "0");
  return `${now.getFullYear()}-${p(now.getMonth() + 1)}-${p(now.getDate())}`;
}

/** An iteration's last day: it runs duration days from its start. */
export const iterationLast = (it: Pick<ProjectIteration, "start_date" | "duration">) => addDays(it.start_date, it.duration - 1);

/** "Jan 5 – Jan 18", as an iteration's dates read. */
export function iterationDates(it: Pick<ProjectIteration, "start_date" | "duration">): string {
  return `${shortDate(it.start_date)} – ${shortDate(iterationLast(it))}`;
}

const MONTHS = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];
export function shortDate(d: string): string {
  const [, m, dd] = d.split("-").map(Number);
  return `${MONTHS[m! - 1]} ${dd}`;
}

/** Whether an iteration is over, under way or to come. */
export function iterationState(it: Pick<ProjectIteration, "start_date" | "duration">, on: string): "completed" | "current" | "upcoming" {
  const t = dayNumber(on);
  const s = dayNumber(it.start_date);
  if (t < s) return "upcoming";
  return t < s + it.duration ? "current" : "completed";
}

/** An iteration being edited: one the field has keeps its id. */
export interface IterationDraft {
  id?: string;
  title: string;
  start_date: string;
  duration: number;
}

/** Iterations in date order. */
export const byStart = <T extends { start_date: string }>(list: T[]) => [...list].sort((a, b) => dayNumber(a.start_date) - dayNumber(b.start_date));

/** The next iteration after the last, of the field's length: titled on from the last number. */
export function nextIteration(list: IterationDraft[], duration: number, start: string): IterationDraft {
  const sorted = byStart(list);
  const last = sorted[sorted.length - 1];
  const from = last ? addDays(last.start_date, last.duration) : start;
  const n = Math.max(0, ...list.map((it) => Number(/(\d+)\s*$/.exec(it.title)?.[1] ?? 0))) + 1;
  return { title: `Iteration ${Math.max(n, list.length + 1)}`, start_date: from, duration };
}

/** The breaks: a gap of days before the iteration at index (in date order). */
export function breaks(list: IterationDraft[]): { before: number; days: number }[] {
  const sorted = byStart(list);
  const out: { before: number; days: number }[] = [];
  for (let k = 1; k < sorted.length; k++) {
    const prev = sorted[k - 1]!;
    const gap = dayNumber(sorted[k]!.start_date) - (dayNumber(prev.start_date) + prev.duration);
    if (gap > 0) out.push({ before: k, days: gap });
  }
  return out;
}

/** The list with a break of days put before the iteration at index: it and those after it move later. */
export function withBreak(list: IterationDraft[], index: number, days: number): IterationDraft[] {
  return byStart(list).map((it, k) => (k >= index ? { ...it, start_date: addDays(it.start_date, days) } : it));
}

/** The list with the break before index taken out: it and those after move back to meet the one before. */
export function withoutBreak(list: IterationDraft[], index: number): IterationDraft[] {
  const sorted = byStart(list);
  const b = breaks(sorted).find((x) => x.before === index);
  return b ? withBreak(sorted, index, -b.days) : sorted;
}

// ---- the roadmap ------------------------------------------------------------

/** What a roadmap's bars are drawn from: two date fields, one, or an iteration field. */
export type RoadmapSource =
  | { kind: "dates"; start: DateRef; end?: DateRef | undefined }
  | { kind: "iteration"; field: ProjectField }
  | { kind: "none" };

/** A date that is a project field's, or an issue field's. */
export interface DateRef {
  key: string;
  name: string;
  fieldId: string;
  issue: boolean;
}

/** A date field of either kind, by a view's key. */
export function dateRef(key: string, fields: ProjectField[], issueFields: IssueFieldRef[]): DateRef | undefined {
  if (key.startsWith("issue_field:")) {
    const f = issueFields.find((x) => `issue_field:${x.id}` === key && x.data_type === "date");
    return f ? { key, name: f.name, fieldId: f.id, issue: true } : undefined;
  }
  const f = fields.find((x) => x.id === key && x.data_type === "date");
  return f ? { key, name: f.name, fieldId: f.id, issue: false } : undefined;
}

/**
 * A roadmap view's dates, from its fields: the first two date fields it
 * names are the start and the target, else the first iteration field it
 * names. A view naming neither uses the project's first date fields, then
 * the owner's issue fields, then the first iteration field.
 */
export function roadmapSource(keys: string[], fields: ProjectField[], issueFields: IssueFieldRef[]): RoadmapSource {
  const dates = keys.map((k) => dateRef(k, fields, issueFields)).filter((d): d is DateRef => !!d);
  if (dates.length) return { kind: "dates", start: dates[0]!, end: dates[1] };
  const it = keys.map((k) => fields.find((f) => f.id === k && f.data_type === "iteration")).find(Boolean);
  if (it) return { kind: "iteration", field: it };
  const own = fields.filter((f) => f.data_type === "date").map((f) => dateRef(f.id, fields, issueFields)!);
  const theirs = issueFields.filter((f) => f.data_type === "date").map((f) => dateRef(`issue_field:${f.id}`, fields, issueFields)!);
  const any = [...own, ...theirs];
  if (any.length) return { kind: "dates", start: any[0]!, end: any[1] };
  const first = fields.find((f) => f.data_type === "iteration");
  return first ? { kind: "iteration", field: first } : { kind: "none" };
}

/** An item's span on the roadmap, first and last day inclusive, or null when it has no date. */
export function spanOf(it: ProjectItem, src: RoadmapSource): { start: string; end: string } | null {
  if (src.kind === "iteration") {
    const v = valueOf(it, src.field.id);
    return v?.iteration ? { start: v.iteration.start_date, end: iterationLast(v.iteration) } : null;
  }
  if (src.kind !== "dates") return null;
  const s = dateValue(it, src.start);
  const e = src.end ? dateValue(it, src.end) : "";
  if (!s && !e) return null;
  const start = s || e;
  const end = e || s;
  return dayNumber(end) < dayNumber(start) ? { start, end: start } : { start, end };
}

/** A date value of an item, of a project field or the issue's. */
export function dateValue(it: ProjectItem, d: DateRef): string {
  const v = d.issue ? it.content?.issue_field_values.find((x) => x.issue_field_id === d.fieldId) : valueOf(it, d.fieldId);
  return typeof v?.value === "string" ? v.value.slice(0, 10) : "";
}

/** What dragging a bar does: move both ends, or one. */
export type DragMode = "move" | "start" | "end";

/** A span moved by days: an end can't pass the other. */
export function dragged(span: { start: string; end: string }, mode: DragMode, days: number): { start: string; end: string } {
  const s = dayNumber(span.start);
  const e = dayNumber(span.end);
  if (mode === "move") return { start: dateOf(s + days), end: dateOf(e + days) };
  if (mode === "start") return { start: dateOf(Math.min(s + days, e)), end: span.end };
  return { start: span.start, end: dateOf(Math.max(e + days, s)) };
}

/** The iteration a day falls in, or the nearest after it, for dropping a bar on an iteration roadmap. */
export function iterationAt<T extends Pick<ProjectIteration, "start_date" | "duration">>(its: T[], day: string): T | undefined {
  const d = dayNumber(day);
  const sorted = byStart(its);
  return sorted.find((it) => d >= dayNumber(it.start_date) && d < dayNumber(it.start_date) + it.duration) ?? sorted.find((it) => dayNumber(it.start_date) > d);
}

/** The days a roadmap shows: every span, and today, with a week either side, from a Monday. */
export function roadmapRange(spans: { start: string; end: string }[], on: string): { first: number; days: number } {
  const t = dayNumber(on);
  let lo = t - 14;
  let hi = t + 60;
  for (const s of spans) {
    lo = Math.min(lo, dayNumber(s.start) - 7);
    hi = Math.max(hi, dayNumber(s.end) + 7);
  }
  // 1970-01-01 was a Thursday: day n is a Monday when (n + 3) % 7 is 0.
  lo -= (((lo + 3) % 7) + 7) % 7;
  return { first: lo, days: hi - lo + 1 };
}
