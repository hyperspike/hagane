// The activity feed's wording (docs/design/activity.md): what an item says
// its actor did, its icon, and runs of pushes folded into one line. The
// server lists every item; grouping is the page's.
import type { ActivityItem } from "@/api/types";
import type { IconName } from "@/icons.gen";

// The filter chips: the categories the server takes (types=).
export const CATEGORIES = [
  { key: "push", label: "Pushes" },
  { key: "issues", label: "Issues" },
  { key: "pulls", label: "Pull requests" },
  { key: "reviews", label: "Reviews" },
  { key: "comments", label: "Comments" },
  { key: "releases", label: "Releases" },
  { key: "repos", label: "Repositories" },
  { key: "members", label: "People" },
] as const;

export type Category = (typeof CATEGORIES)[number]["key"];

// A ref's short name: main for refs/heads/main, v1 for refs/tags/v1.
export function refName(ref: string | undefined): string {
  return (ref ?? "").replace(/^refs\/(heads|tags)\//, "");
}

const pushVerbs: Record<string, Record<string, string>> = {
  branch: { "push.created": "created branch", "push.updated": "pushed to", "push.deleted": "deleted branch" },
  tag: { "push.created": "created tag", "push.updated": "moved tag", "push.deleted": "deleted tag" },
};

const repoIcons: Record<string, IconName> = {
  "repo.forked": "repo-forked",
  "repo.imported": "download",
  "repo.renamed": "pencil",
  "repo.transferred": "arrow-switch",
  "repo.visibility_changed": "eye",
  "repo.archived": "archive",
};

// verb is what the actor did, before what it was done to: "merged pull
// request", "commented on", "pushed to".
export function verb(it: ActivityItem): string {
  const s = it.subject;
  switch (it.type) {
    case "issue.opened":
      return "opened issue";
    case "issue.closed":
      return s.state_reason === "not_planned" ? "closed as not planned" : s.state_reason === "duplicate" ? "closed as a duplicate" : "closed issue";
    case "issue.reopened":
      return "reopened issue";
    case "pull.opened":
      return s.draft ? "opened draft pull request" : "opened pull request";
    case "pull.closed":
      return "closed pull request";
    case "pull.reopened":
      return "reopened pull request";
    case "pull.merged":
      return "merged pull request";
    case "pull.ready_for_review":
      return "marked ready for review";
    case "issue_comment.created":
      return "commented on";
    case "pull_review.submitted":
      return s.review?.state === "approved" ? "approved" : s.review?.state === "changes_requested" ? "requested changes on" : "reviewed";
    case "push.created":
    case "push.updated":
    case "push.deleted":
      return pushVerbs[s.ref_kind ?? "branch"]![it.type] ?? "pushed to";
    case "release.published":
      return s.release?.prerelease ? "published prerelease" : "released";
    case "repo.created":
      return "created repository";
    case "repo.forked":
      return "made the fork";
    case "repo.imported":
      return "imported";
    case "repo.renamed":
      return "renamed";
    case "repo.transferred":
      return "accepted the transfer of";
    case "repo.visibility_changed":
      return "made";
    case "repo.archived":
      return "archived";
    case "repo.unarchived":
      return "unarchived";
    case "member.added":
    case "team_member.added":
      return "added";
    case "member.role_changed":
      return "changed the role of";
    case "member.removed":
    case "team_member.removed":
      return isLeaving(it) ? "left" : "removed";
  }
  // A type this page doesn't know yet (the server sends only those listed).
  return "updated";
}

// Whether someone removed themselves.
export const isLeaving = (it: ActivityItem): boolean => it.type.endsWith("member.removed") && it.actor.login === it.subject.member?.login;

// What follows the member's name, before where it was: "added bob to".
export function memberPlace(it: ActivityItem): string {
  if (it.type.endsWith(".added")) return "to";
  if (it.type.endsWith(".removed")) return isLeaving(it) ? "" : "from";
  return "in";
}

// detail ends a repo's or member's line, after what it names: "from old to
// new", "private", "as owner". Empty when there is nothing more to say.
export function detail(it: ActivityItem): string {
  const s = it.subject;
  switch (it.type) {
    case "repo.forked":
      return s.from ? `of ${s.from}` : "";
    case "repo.renamed":
      return `from ${s.from} to ${s.name}`;
    case "repo.transferred":
      return `from ${s.from}`;
    case "repo.visibility_changed":
      return s.visibility ?? "";
    case "member.added":
      return s.role ? `as ${s.role}` : "";
    case "team_member.added":
      return s.role === "maintainer" ? "as maintainer" : "";
    case "member.role_changed":
      return `from ${s.from} to ${s.role}`;
  }
  return "";
}

// icon is the item's Octicon.
export function icon(it: ActivityItem): IconName {
  const s = it.subject;
  switch (s.kind) {
    case "issue":
      return it.type === "issue.closed" ? "issue-closed" : it.type === "issue.reopened" ? "issue-reopened" : "issue-opened";
    case "pull":
      return it.type === "pull.merged" ? "git-merge" : it.type === "pull.closed" ? "git-pull-request-closed" : "git-pull-request";
    case "comment":
      return "comment";
    case "review":
      return s.review?.state === "approved" ? "check" : s.review?.state === "changes_requested" ? "diff" : "eye";
    case "push":
      if (it.type === "push.deleted") return "trash";
      return s.ref_kind === "tag" ? "tag" : it.type === "push.created" ? "git-branch" : "git-commit";
    case "release":
      return "package";
    case "repo":
      return repoIcons[it.type] ?? "repo";
    case "member":
      return it.type.startsWith("team_member.") ? "people" : it.type === "member.added" ? "person-add" : "person";
  }
  return "dot-fill";
}

// A line of the feed: an item, and for a run of pushes the others it
// stands for (newest first, as listed).
export interface FeedLine {
  item: ActivityItem;
  more: ActivityItem[];
}

const HOUR = 60 * 60 * 1000;

// group folds consecutive pushes to one ref, by one actor, within an hour
// of the run's newest, into one line: "pushed 4 times to main".
export function group(items: ActivityItem[]): FeedLine[] {
  const out: FeedLine[] = [];
  for (const it of items) {
    const last = out[out.length - 1];
    if (
      last &&
      it.type === "push.updated" &&
      last.item.type === "push.updated" &&
      last.item.actor.login === it.actor.login &&
      last.item.repository?.id === it.repository?.id &&
      last.item.subject.ref === it.subject.ref &&
      Date.parse(last.item.at) - Date.parse(it.at) <= HOUR
    ) {
      last.more.push(it);
      continue;
    }
    out.push({ item: it, more: [] });
  }
  return out;
}

// The commits a push line shows, and how many more there are: across a
// run, the newest push's first. total is undefined until the server
// counts commits (activity.md, F3).
export function pushCommits(line: FeedLine, show = 3): { commits: { sha: string; message: string }[]; more: number; total: number | undefined } {
  const all = [line.item, ...line.more];
  const commits = all.flatMap((p) => p.subject.commits ?? []);
  const counted = all.every((p) => p.subject.total_commits !== undefined);
  const total = counted ? all.reduce((n, p) => n + (p.subject.total_commits ?? 0), 0) : undefined;
  const shown = commits.slice(0, show);
  return { commits: shown, more: Math.max((total ?? commits.length) - shown.length, 0), total };
}

// The range a run of pushes covers: from before its oldest to after its
// newest, for the compare view.
export function pushRange(line: FeedLine): { before: string; after: string } {
  const oldest = line.more.length ? line.more[line.more.length - 1]! : line.item;
  return { before: oldest.subject.before ?? "", after: line.item.subject.after ?? "" };
}
