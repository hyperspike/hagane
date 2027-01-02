// What a project's layouts share: the project as the page loaded it, the
// view shown, and the writes a cell or a bar makes. A value of the
// project's own is the item's; an issue field's is the issue's, so it is
// written to the issue, which needs what the issue needs.
import { api } from "@/api/client";
import type { Label, Milestone, Project, ProjectField, ProjectItem, ProjectView } from "@/api/types";
import { ApiError, call } from "./load";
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
export async function setIssueFields(at: ProjectAt, it: ProjectItem, values: { field: string; value: unknown }[]): Promise<ProjectItem> {
  await callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: issueAt(it) }, body: { issue_field_values: values } }));
  return getItem(at, it.id);
}

/**
 * The item read again after a write to its issue: null when the reader
 * can no longer see it (unassigned from a confidential issue they read only
 * as its assignee), so the layout drops it rather than show what it was.
 */
export async function reread(at: ProjectAt, it: ProjectItem): Promise<ProjectItem | null> {
  try {
    return await getItem(at, it.id);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}

// The issue's own writes, as its page makes them (thread.ts): each needs
// what the issue's operation needs on its repo, whatever the project lets.
const issuePatch = (it: ProjectItem, body: { title?: string; milestone?: string; clear_milestone?: boolean }) =>
  callSettled(api.PATCH("/repos/{owner}/{repo}/issues/{number}", { params: { path: issueAt(it) }, body }));
export const renameIssue = (it: ProjectItem, title: string) => issuePatch(it, { title });
export const setIssueMilestone = (it: ProjectItem, m: Milestone | null) => issuePatch(it, m ? { milestone: m.id } : { clear_milestone: true });
export const addIssueLabel = (it: ProjectItem, l: Label) =>
  callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/labels", { params: { path: issueAt(it) }, body: { labels: [l.name] } }));
export const removeIssueLabel = (it: ProjectItem, l: Label) =>
  callSettled(api.DELETE("/repos/{owner}/{repo}/issues/{number}/labels/{label_id}", { params: { path: { ...issueAt(it), label_id: l.id } } }));
export const assignIssue = (it: ProjectItem, logins: string[]) =>
  callSettled(api.POST("/repos/{owner}/{repo}/issues/{number}/assignees", { params: { path: issueAt(it) }, body: { assignees: logins } }));
export const unassignIssue = (it: ProjectItem, login: string) =>
  callSettled(api.DELETE("/repos/{owner}/{repo}/issues/{number}/assignees/{login}", { params: { path: { ...issueAt(it), login } } }));

// A repo's labels and open milestones, read when an editor of them opens.
const repoOf = (it: ProjectItem) => ({ owner: it.content!.repository.owner, repo: it.content!.repository.name });
export const repoLabels = async (it: ProjectItem): Promise<Label[]> =>
  (await call(api.GET("/repos/{owner}/{repo}/labels", { params: { path: repoOf(it), query: { limit: 100 } } }))).items.filter((l) => !l.archived);
export const repoMilestones = async (it: ProjectItem): Promise<Milestone[]> =>
  (await call(api.GET("/repos/{owner}/{repo}/milestones", { params: { path: repoOf(it), query: { state: "open", limit: 100 } } }))).items;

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
