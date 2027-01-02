// What a project's layouts share: the project as the page loaded it, the
// view shown, and the writes a cell or a bar makes. A value of the
// project's own is the item's; an issue field's is the issue's, so it is
// written to the issue, which needs what the issue needs.
import { api } from "@/api/client";
import type { Project, ProjectField, ProjectItem, ProjectView } from "@/api/types";
import { callSettled } from "./mutate";
import { getItem, setValue, updateItem, type ProjectAt } from "./projectCalls";
import { inputValue, type Column, type DateRef, type IssueFieldDef } from "./projects";

export interface ProjectCtx {
  at: ProjectAt;
  project: Project;
  fields: ProjectField[];
  view: ProjectView;
  issueDefs: IssueFieldDef[];
  canWrite: boolean;
  /** The filter shown: the view's, or one being edited. */
  filter: string;
  /** Whether that filter isn't the view's saved one. */
  dirty: boolean;
  /** What the layouts ask the API for besides the view: the filter when it isn't the view's, and a slice. */
  q: string;
  /** The archived items instead. */
  archived: boolean;
  /** What the page says: an error, and a status for screen readers. */
  say: { error: string; status: string };
}

/** The issue an item is, as its paths name it. */
const issueAt = (it: ProjectItem) => {
  const c = it.content!;
  return { owner: c.repository.owner, repo: c.repository.name, number: c.number };
};

/** Issue fields set on the item's issue, then the item read again. */
export async function setIssueFields(at: ProjectAt, it: ProjectItem, values: { field: string; value: string | number | null }[]): Promise<ProjectItem> {
  await callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: issueAt(it) }, body: { issue_field_values: values } }));
  return getItem(at, it.id);
}

/** A cell's new value, from its editor's text. */
export function setCell(at: ProjectAt, it: ProjectItem, c: Column, raw: string, defs: IssueFieldDef[]): Promise<ProjectItem> {
  if (c.kind === "field") {
    const f = c.field;
    const value = f.data_type === "single_select" || f.data_type === "iteration" ? raw || null : inputValue(f.data_type, raw);
    return setValue(at, it.id, f.id, value);
  }
  if (c.kind === "issue_field") {
    const def = defs.find((d) => d.id === c.issueField.id);
    const value = def?.data_type === "single_select" ? raw || null : inputValue(def?.data_type ?? "text", raw);
    return setIssueFields(at, it, [{ field: c.issueField.id, value }]);
  }
  return Promise.reject(new Error("That column isn't one to set."));
}

/**
 * A roadmap's new dates: one write to the item for the project's fields,
 * one to the issue for issue fields (two when the view mixes them).
 */
export async function setDates(at: ProjectAt, it: ProjectItem, sets: { ref: DateRef; value: string | null }[]): Promise<ProjectItem> {
  const own = sets.filter((s) => !s.ref.issue);
  const theirs = sets.filter((s) => s.ref.issue);
  let out = it;
  if (own.length) out = await updateItem(at, it.id, { fields: own.map((s) => ({ field: s.ref.fieldId, value: s.value })) });
  if (theirs.length) out = await setIssueFields(at, out, theirs.map((s) => ({ field: s.ref.fieldId, value: s.value })));
  return out;
}
