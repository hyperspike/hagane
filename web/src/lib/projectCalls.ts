// The projects API, as the project pages call it, and what a refused
// write says to the person. Every write throws an ApiError when refused;
// the pages show write() for it, never nothing.
import { api } from "@/api/client";
import type {
  IssueProject,
  Project,
  ProjectCollaborator,
  ProjectField,
  ProjectItem,
  ProjectItemPage,
  ProjectRole,
  ProjectView,
  ProjectViewInput,
  ProjectWorkflow,
  ProjectWorkflowKind,
  SetProjectItemValue,
} from "@/api/types";
import type { components } from "@/api/schema";
import { ApiError, call } from "./load";
import { callSettled, done, failure } from "./mutate";
import { clearsAsAbsent } from "./projects";

type S = components["schemas"];

/** A project, as its paths name it. */
export interface ProjectAt {
  owner: string;
  project_number: number;
}

/** A refused write as a sentence: what the API said, or what its status means. */
export function refusal(e: unknown): string {
  if (e instanceof ApiError) {
    const said = e.problem?.detail;
    if (e.status === 404) return said && said !== "Not found." ? said : "It isn't there any more, or you can no longer see it. Reload the page.";
    if (e.status === 409) return said ?? "It changed meanwhile. Reload the page and try again.";
    if (e.status === 403) return said ?? "You don't have permission to do that here.";
    if (e.status === 422 || e.status === 400) return e.problem?.errors?.map((f) => `${f.field}: ${f.message}`).join("; ") || said || "The server refused that.";
  }
  return failure(e);
}

export const getProject = (at: ProjectAt) => call(api.GET("/projects/{owner}/{project_number}", { params: { path: at } }));
export const updateProject = (at: ProjectAt, body: S["UpdateProject"]) => call(api.PATCH("/projects/{owner}/{project_number}", { params: { path: at }, body }));
export const deleteProject = (at: ProjectAt) => done(api.DELETE("/projects/{owner}/{project_number}", { params: { path: at } }));

export const listFields = async (at: ProjectAt): Promise<ProjectField[]> =>
  (await call(api.GET("/projects/{owner}/{project_number}/fields", { params: { path: at } }))).items;
export const createField = (at: ProjectAt, body: S["CreateProjectField"]) => call(api.POST("/projects/{owner}/{project_number}/fields", { params: { path: at }, body }));
export const updateField = (at: ProjectAt, id: string, body: S["UpdateProjectField"]) =>
  call(api.PATCH("/projects/{owner}/{project_number}/fields/{field_id}", { params: { path: { ...at, field_id: id } }, body }));
export const deleteField = (at: ProjectAt, id: string) => done(api.DELETE("/projects/{owner}/{project_number}/fields/{field_id}", { params: { path: { ...at, field_id: id } } }));

export const listViews = async (at: ProjectAt): Promise<ProjectView[]> =>
  (await call(api.GET("/projects/{owner}/{project_number}/views", { params: { path: at } }))).items;
export const createView = (at: ProjectAt, body: ProjectViewInput) => call(api.POST("/projects/{owner}/{project_number}/views", { params: { path: at }, body }));
export const updateView = (at: ProjectAt, n: number, body: ProjectViewInput) =>
  call(api.PATCH("/projects/{owner}/{project_number}/views/{view_number}", { params: { path: { ...at, view_number: n } }, body }));
export const deleteView = (at: ProjectAt, n: number) => done(api.DELETE("/projects/{owner}/{project_number}/views/{view_number}", { params: { path: { ...at, view_number: n } } }));

export interface ItemQuery {
  view?: number | undefined;
  q?: string | undefined;
  archived?: boolean | undefined;
  cursor?: string | undefined;
  limit?: number | undefined;
  /** Ask for total_count, which costs the server a look at every item. */
  count?: boolean | undefined;
  /** A select or iteration field: counts of the matching items by its value. */
  countsBy?: string | undefined;
}
export function listItems(at: ProjectAt, o: ItemQuery): Promise<ProjectItemPage> {
  const query = {
    limit: o.limit ?? 50,
    ...(o.view ? { view: o.view } : {}),
    ...(o.q ? { q: o.q } : {}),
    ...(o.archived ? { archived: true } : {}),
    ...(o.cursor ? { cursor: o.cursor } : {}),
    ...(o.count ? { count: true } : {}),
    ...(o.countsBy ? { counts_by: o.countsBy } : {}),
  };
  return call(api.GET("/projects/{owner}/{project_number}/items", { params: { path: at, query } }));
}
const itemPath = (at: ProjectAt, id: string) => ({ ...at, item_id: id });
export const getItem = (at: ProjectAt, id: string) => call(api.GET("/projects/{owner}/{project_number}/items/{item_id}", { params: { path: itemPath(at, id) } }));
export const addItem = (at: ProjectAt, body: S["AddProjectItem"]) =>
  callSettled(api.POST("/projects/{owner}/{project_number}/items", { params: { path: at }, body: clearsAsAbsent(body) }));
export const updateItem = (at: ProjectAt, id: string, body: S["UpdateProjectItem"]): Promise<ProjectItem> =>
  callSettled(api.PATCH("/projects/{owner}/{project_number}/items/{item_id}", { params: { path: itemPath(at, id) }, body: clearsAsAbsent(body) }));
export const deleteItem = (at: ProjectAt, id: string) => done(api.DELETE("/projects/{owner}/{project_number}/items/{item_id}", { params: { path: itemPath(at, id) } }));
export const convertItem = (at: ProjectAt, id: string, repository: string) =>
  callSettled(api.POST("/projects/{owner}/{project_number}/items/{item_id}/convert", { params: { path: itemPath(at, id) }, body: { repository } }));

/** One field's value set, or cleared with null. */
export const setValue = (at: ProjectAt, id: string, field: string, value: unknown) => updateItem(at, id, { fields: [{ field, value } as SetProjectItemValue] });

export const listWorkflows = async (at: ProjectAt): Promise<ProjectWorkflow[]> =>
  (await call(api.GET("/projects/{owner}/{project_number}/workflows", { params: { path: at } }))).items;
export const updateWorkflow = (at: ProjectAt, kind: ProjectWorkflowKind, body: S["UpdateProjectWorkflow"]) =>
  call(api.PATCH("/projects/{owner}/{project_number}/workflows/{workflow}", { params: { path: { ...at, workflow: kind } }, body }));

export const listCollaborators = async (at: ProjectAt): Promise<ProjectCollaborator[]> =>
  (await call(api.GET("/projects/{owner}/{project_number}/collaborators", { params: { path: at } }))).items;
export const setCollaborator = (at: ProjectAt, login: string, role: ProjectRole) =>
  call(api.PUT("/projects/{owner}/{project_number}/collaborators/{login}", { params: { path: { ...at, login } }, body: { role } }));
export const removeCollaborator = (at: ProjectAt, login: string) => done(api.DELETE("/projects/{owner}/{project_number}/collaborators/{login}", { params: { path: { ...at, login } } }));
export const setTeam = (at: ProjectAt, team: string, role: ProjectRole) => call(api.PUT("/projects/{owner}/{project_number}/teams/{team}", { params: { path: { ...at, team } }, body: { role } }));
export const removeTeam = (at: ProjectAt, team: string) => done(api.DELETE("/projects/{owner}/{project_number}/teams/{team}", { params: { path: { ...at, team } } }));

export type ProjectState = "open" | "closed" | "all";

/** An owner's projects: an org's, or else a user's (404 from the org's path). */
export async function ownerProjects(owner: string, state: ProjectState, cursor?: string): Promise<{ items: Project[]; next_cursor?: string | null }> {
  const query = { state, limit: 30, ...(cursor ? { cursor } : {}) };
  try {
    return await call(api.GET("/orgs/{org}/projects", { params: { path: { org: owner }, query } }));
  } catch (e) {
    if (!(e instanceof ApiError && e.status === 404)) throw e;
  }
  return call(api.GET("/users/{login}/projects", { params: { path: { login: owner }, query } }));
}

/** A repo's linked projects that you can read. */
export async function repoProjects(r: { owner: string; repo: string }, state: ProjectState, cursor?: string): Promise<{ items: Project[]; next_cursor?: string | null }> {
  const query = { state, limit: 30, ...(cursor ? { cursor } : {}) };
  return call(api.GET("/repos/{owner}/{repo}/projects", { params: { path: r, query } }));
}
/** A project's linked repos that you can read. */
export const projectRepos = async (at: ProjectAt) => (await call(api.GET("/projects/{owner}/{project_number}/repos", { params: { path: at, query: { limit: 100 } } }))).items;
export const linkRepo = (at: ProjectAt, repo: string) => call(api.PUT("/projects/{owner}/{project_number}/repos/{repo}", { params: { path: { ...at, repo } } }));
export const unlinkRepo = (at: ProjectAt, repo: string) => done(api.DELETE("/projects/{owner}/{project_number}/repos/{repo}", { params: { path: { ...at, repo } } }));
/** The repo's side: its settings writers take a project off it, without administering the project. */
export const unlinkFromRepo = (r: { owner: string; repo: string }, project_number: number) =>
  done(api.DELETE("/repos/{owner}/{repo}/projects/{project_number}", { params: { path: { ...r, project_number } } }));

export const createOrgProject = (org: string, body: S["CreateProject"]) => call(api.POST("/orgs/{org}/projects", { params: { path: { org } }, body }));
export const createUserProject = (body: S["CreateProject"]) => call(api.POST("/user/projects", { body }));

export const issueProjects = async (at: { owner: string; repo: string; number: number }): Promise<IssueProject[]> =>
  (await call(api.GET("/repos/{owner}/{repo}/issues/{number}/projects", { params: { path: at } }))).items;

/** The owner's issue fields, for a project's columns: an org's, or your own; [] when they can't be read. */
export async function ownerIssueFields(owner: string, mine: boolean): Promise<{ id: string; name: string; data_type: string; options: S["IssueFieldOption"][] }[]> {
  try {
    if (mine) return (await call(api.GET("/user/issue-fields"))).items;
    return (await call(api.GET("/orgs/{org}/issue-fields", { params: { path: { org: owner } } }))).items;
  } catch {
    return [];
  }
}

/** Whether a project lets you do p: project.read, project.write or project.admin. */
export const may = (j: Project | undefined, p: "project.read" | "project.write" | "project.admin") => !!j?.viewer_permissions.includes(p);
