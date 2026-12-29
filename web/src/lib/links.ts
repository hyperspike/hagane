// Route locations for the repo pages. Refs may contain "/" (feature/x):
// the router encodes it inside the single :ref segment as %2F. Paths are
// repeatable params, so their "/" stay as they are.
import type { RouteLocationRaw } from "vue-router";

export interface RepoRef {
  owner: string;
  repo: string;
}

const segs = (path: string) => (path ? path.split("/") : []);

export const repoLink = (r: RepoRef): RouteLocationRaw => ({ name: "repo", params: { owner: r.owner, repo: r.repo } });
export const forksLink = (r: RepoRef): RouteLocationRaw => ({ name: "forks", params: { owner: r.owner, repo: r.repo } });

export const treeLink = (r: RepoRef, ref: string, path = ""): RouteLocationRaw => ({
  name: "tree",
  params: { owner: r.owner, repo: r.repo, ref, path: segs(path) },
});

export const blobLink = (r: RepoRef, ref: string, path: string, line?: number): RouteLocationRaw => ({
  name: "blob",
  params: { owner: r.owner, repo: r.repo, ref, path: segs(path) },
  ...(line ? { hash: `#L${line}` } : {}),
});

export const blameLink = (r: RepoRef, ref: string, path: string): RouteLocationRaw => ({
  name: "blame",
  params: { owner: r.owner, repo: r.repo, ref, path: segs(path) },
});

// Changing files on a branch: a new file in a directory, uploads to one,
// and editing or deleting a file.
export const fileActionLink = (name: "new-file" | "upload-files" | "edit-file" | "delete-file", r: RepoRef, ref: string, path = ""): RouteLocationRaw => ({
  name,
  params: { owner: r.owner, repo: r.repo, ref, path: segs(path) },
});

/** The source at a ref, as an archive: a download, from the UI API. */
export const archiveURL = (r: RepoRef, ref: string, format: "zip" | "tar.gz"): string =>
  `/api/ui/repos/${encodeURIComponent(r.owner)}/${encodeURIComponent(r.repo)}/archive?${new URLSearchParams({ ref, format })}`;

export const historyLink = (r: RepoRef, ref: string, path = ""): RouteLocationRaw => ({
  name: "commits",
  params: { owner: r.owner, repo: r.repo, ref, path: segs(path) },
});

export const commitLink = (r: RepoRef, sha: string): RouteLocationRaw => ({
  name: "commit",
  params: { owner: r.owner, repo: r.repo, sha },
});

export const branchesLink = (r: RepoRef): RouteLocationRaw => ({ name: "branches", params: { owner: r.owner, repo: r.repo } });
export const releasesLink = (r: RepoRef): RouteLocationRaw => ({ name: "releases", params: { owner: r.owner, repo: r.repo } });
export const newReleaseLink = (r: RepoRef): RouteLocationRaw => ({ name: "new-release", params: { owner: r.owner, repo: r.repo } });
export const releaseLink = (r: RepoRef, tag: string): RouteLocationRaw => ({ name: "release", params: { owner: r.owner, repo: r.repo, tag } });
/** The repo's security advisories, and one of them by its HGSA id. */
export const advisoriesLink = (r: RepoRef): RouteLocationRaw => ({ name: "advisories", params: { owner: r.owner, repo: r.repo } });
/** A new draft advisory, or (report) a private vulnerability report. */
export const newAdvisoryLink = (r: RepoRef, report = false): RouteLocationRaw => ({ name: "new-advisory", params: { owner: r.owner, repo: r.repo }, query: report ? { report: "1" } : {} });
export const advisoryLink = (r: RepoRef, id: string): RouteLocationRaw => ({ name: "advisory", params: { owner: r.owner, repo: r.repo, id } });
export const editReleaseLink = (r: RepoRef, tag: string): RouteLocationRaw => ({ name: "edit-release", params: { owner: r.owner, repo: r.repo, tag } });
export const packagesLink = (r: RepoRef): RouteLocationRaw => ({ name: "packages", params: { owner: r.owner, repo: r.repo } });
/** A package's versions; image is its name below the repo's, "" for the repo's own. */
export const packageLink = (r: RepoRef, image: string): RouteLocationRaw => ({ name: "package", params: { owner: r.owner, repo: r.repo }, query: image ? { image } : {} });
export const packageVersionLink = (r: RepoRef, image: string, digest: string): RouteLocationRaw => ({
  name: "package-version",
  params: { owner: r.owner, repo: r.repo, digest },
  query: image ? { image } : {},
});
/** A package of npm's (later PyPI's, Maven's), by its name within the org. */
export const libraryLink = (r: RepoRef, format: string, name: string): RouteLocationRaw => ({
  name: "library",
  params: { owner: r.owner, repo: r.repo, format, name },
});
export const activityLink = (r: RepoRef): RouteLocationRaw => ({ name: "repo-activity", params: { owner: r.owner, repo: r.repo } });

export const compareLink = (r: RepoRef, base: string, head: string): RouteLocationRaw => ({
  name: "compare",
  params: { owner: r.owner, repo: r.repo },
  query: { base, head },
});

// The Graph tab; no ref is the default branch.
export const graphLink = (r: RepoRef, ref = ""): RouteLocationRaw => ({ name: "graph", params: { owner: r.owner, repo: r.repo }, query: ref ? { ref } : {} });

// A symbol page: a node of the branch's graph. Keys belong to one branch's
// graph, so the ref goes with them.
export const graphNodeLink = (r: RepoRef, key: string, ref = "", view = ""): RouteLocationRaw => ({
  name: "graph-node",
  params: { owner: r.owner, repo: r.repo, key },
  query: { ...(ref ? { ref } : {}), ...(view ? { view } : {}) },
});

// The Graph tab's other pages, each on one branch's graph; query carries
// what was asked, so a result can be linked to.
type GraphQuery = Record<string, string | string[] | undefined>;
const graphPage =
  (name: string) =>
  (r: RepoRef, ref = "", query: GraphQuery = {}): RouteLocationRaw => ({
    name,
    params: { owner: r.owner, repo: r.repo },
    query: Object.fromEntries(Object.entries({ ref: ref || undefined, ...query }).filter(([, v]) => v !== undefined && v !== "")) as Record<string, string | string[]>,
  });
export const graphSearchLink = graphPage("graph-search");
/** All of a graph's hubs, communities or import cycles. */
export const graphListLink = (r: RepoRef, list: "hubs" | "communities" | "cycles", ref = "", query: GraphQuery = {}): RouteLocationRaw => {
  const to = graphPage("graph-list")(r, ref, query) as { name: string; params: Record<string, string>; query: Record<string, string | string[]> };
  return { ...to, params: { ...to.params, list } };
};
export const graphPathLink = graphPage("graph-path");
export const graphAskLink = graphPage("graph-ask");
export const graphCompareLink = graphPage("graph-compare");
export const graphRulesLink = graphPage("graph-rules");
export const graphFindingsLink = graphPage("graph-findings");
export const graphLicencesLink = graphPage("graph-licences");
export const graphMapLink = graphPage("graph-map");
export const graphCommunityLink = (r: RepoRef, id: number, ref = ""): RouteLocationRaw => ({
  name: "graph-community",
  params: { owner: r.owner, repo: r.repo, id: String(id) },
  query: ref ? { ref } : {},
});

export const settingsLink = (r: RepoRef): RouteLocationRaw => ({ name: "settings", params: { owner: r.owner, repo: r.repo } });
export const queueLink = (r: RepoRef, branch: string): RouteLocationRaw => ({ name: "merge-queue", params: { owner: r.owner, repo: r.repo }, query: { branch } });
export const newOrgLink: RouteLocationRaw = { name: "new-org" };
export const orgSettingsLink = (org: string, section: "" | "members" | "transfers" | "imports" | "export" | "deleted" | "labels" | "issue-types" | "teams" | "bots" | "agents" | "outside-agents" | "agent-budgets" | "agent-models" | "agent-hidden" | "rules" | "approval-rules" | "actions-policy" | "licence-policy" | "code-graph" | "packages" | "storage" | "runners" | "secrets" | "ip-allowlist" | "hooks" | "security" | "blocks" | "audit" = ""): RouteLocationRaw => ({
  name: section ? `org-${section}` : "org-settings",
  params: { org },
});
export const orgBotLink = (org: string, login: string): RouteLocationRaw => ({ name: "org-bot", params: { org, login } });
export const orgAgentLink = (org: string, login: string): RouteLocationRaw => ({ name: "org-agent", params: { org, login } });
export const orgTeamLink = (org: string, team: string): RouteLocationRaw => ({ name: "org-team", params: { org, team } });
export const rulesLink = (r: RepoRef): RouteLocationRaw => ({ name: "settings-rules", params: { owner: r.owner, repo: r.repo } });
export const hooksLink = (r: RepoRef): RouteLocationRaw => ({ name: "settings-hooks", params: { owner: r.owner, repo: r.repo } });
export const hookLink = (r: RepoRef, id?: string): RouteLocationRaw =>
  id ? { name: "settings-hook", params: { owner: r.owner, repo: r.repo, id } } : { name: "settings-hook-new", params: { owner: r.owner, repo: r.repo } };

export const ownerLink = (owner: string): RouteLocationRaw => ({ name: "owner", params: { owner } });

/** A route param as one string (repeatable params arrive as arrays). */
export function param(v: string | string[] | undefined): string {
  return Array.isArray(v) ? v.join("/") : (v ?? "");
}

export const issuesLink = (r: RepoRef, query: Record<string, string> = {}): RouteLocationRaw => ({
  name: "issues",
  params: { owner: r.owner, repo: r.repo },
  query,
});

export const issueLink = (r: RepoRef, number: number, hash = ""): RouteLocationRaw => ({
  name: "issue",
  params: { owner: r.owner, repo: r.repo, number: String(number) },
  ...(hash ? { hash } : {}),
});

export const newIssueLink = (r: RepoRef): RouteLocationRaw => ({ name: "new-issue", params: { owner: r.owner, repo: r.repo } });

export const labelsLink = (r: RepoRef): RouteLocationRaw => ({ name: "labels", params: { owner: r.owner, repo: r.repo } });

export const milestonesLink = (r: RepoRef): RouteLocationRaw => ({ name: "milestones", params: { owner: r.owner, repo: r.repo } });

export const conflictsLink = (r: RepoRef, number: number): RouteLocationRaw => ({ name: "pull-conflicts", params: { owner: r.owner, repo: r.repo, number: String(number) } });
export const pullsLink = (r: RepoRef, query: Record<string, string> = {}): RouteLocationRaw => ({
  name: "pulls",
  params: { owner: r.owner, repo: r.repo },
  query,
});

export const pullLink = (r: RepoRef, number: number, tab: "" | "commits" | "files" | "impact" | "evidence" = "", hash = ""): RouteLocationRaw => ({
  name: tab ? `pull-${tab}` : "pull",
  params: { owner: r.owner, repo: r.repo, number: String(number) },
  ...(hash ? { hash } : {}),
});
export const actionsLink = (r: RepoRef, query: Record<string, string> = {}): RouteLocationRaw => ({ name: "actions", params: { owner: r.owner, repo: r.repo }, query });
export const runLink = (r: RepoRef, number: number, job?: number): RouteLocationRaw => ({
  name: "run",
  params: { owner: r.owner, repo: r.repo, number: String(number) },
  ...(job ? { query: { job: String(job) } } : {}),
});

// Forge-wide search: what to find, and which tab of results. Issues and
// pull requests are the default tab; code may search by meaning.
export type SearchType = "issues" | "repositories" | "orgs" | "code";
export const searchLink = (q: string, type: SearchType = "issues", meaning = false): RouteLocationRaw => ({
  name: "search",
  query: { ...(q ? { q } : {}), ...(type !== "issues" ? { type } : {}), ...(type === "code" && meaning ? { mode: "meaning" } : {}) },
});

// Projects: an owner's list, a project's views, and its settings.
export const projectsLink = (owner: string, closed = false): RouteLocationRaw => ({ name: "projects", params: { owner }, query: closed ? { state: "closed" } : {} });
export const projectLink = (owner: string, number: number, view?: number): RouteLocationRaw =>
  view ? { name: "project-view", params: { owner, number: String(number), view: String(view) } } : { name: "project", params: { owner, number: String(number) } };
export type ProjectSection = "" | "fields" | "workflows" | "access" | "repositories";
/** A repo's Projects tab: the projects linked to it. */
export const repoProjectsLink = (r: RepoRef): RouteLocationRaw => ({ name: "repo-projects", params: { owner: r.owner, repo: r.repo } });
export const projectSettingsLink = (owner: string, number: number, section: ProjectSection = ""): RouteLocationRaw => ({
  name: "project-settings",
  params: { owner, number: String(number), section },
});
export const agentTasksLink = (r: RepoRef, query: Record<string, string> = {}): RouteLocationRaw => ({ name: "agent-tasks", params: { owner: r.owner, repo: r.repo }, query });
export const agentTaskLink = (r: RepoRef, number: number): RouteLocationRaw => ({ name: "agent-task", params: { owner: r.owner, repo: r.repo, number: String(number) } });
