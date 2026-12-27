// Webhook event subscriptions: "*", whole families ("issue.*"), or exact
// event types ("pull.merged"), as the API takes them.

export interface EventGroup {
  pattern: string;
  label: string;
  help: string;
}

/** The families a repo's events come in, for the picker. */
export const EVENT_GROUPS: EventGroup[] = [
  { pattern: "push.*", label: "Pushes", help: "Branches and tags created, moved or deleted." },
  { pattern: "branch.*", label: "Branches", help: "Created or deleted here." },
  { pattern: "pull.*", label: "Pull requests", help: "Opened, edited, closed, merged, pushed to, review requests, auto-merge." },
  { pattern: "pull_review.*", label: "Reviews", help: "Submitted or dismissed." },
  { pattern: "pull_review_comment.*", label: "Review comments", help: "Line comments made, edited or deleted." },
  { pattern: "pull_review_thread.*", label: "Review threads", help: "Resolved or unresolved." },
  { pattern: "release.*", label: "Releases", help: "Published, edited or deleted. Drafts send nothing." },
  { pattern: "package.*", label: "Packages", help: "Images pushed, tagged, untagged or deleted." },
  { pattern: "status.*", label: "Commit statuses", help: "Checks reporting on commits." },
  { pattern: "workflow_run.*", label: "Workflow runs", help: "Requested, started and completed." },
  { pattern: "workflow_job.*", label: "Workflow jobs", help: "Waiting, queued, started and completed." },
  { pattern: "issue.*", label: "Issues", help: "Opened, edited, closed, labelled, assigned and the rest." },
  { pattern: "issue_comment.*", label: "Issue comments", help: "Made, edited or deleted, on issues and pull requests." },
  { pattern: "label.*", label: "Labels", help: "Created, edited or deleted." },
  { pattern: "milestone.*", label: "Milestones", help: "Created, edited or deleted." },
  { pattern: "repo.*", label: "Repository", help: "Created, forked, renamed, transferred, archived, or made public or private." },
  { pattern: "member.*", label: "Members", help: "Added, removed or given another role, on a repository or in the organization." },
  { pattern: "team_member.*", label: "Team members", help: "Added to a team or removed. For organization webhooks." },
];

/** What a delivery looks like, for the tool that reads it. */
export const FORMATS: { format: "hagane" | "github" | "gitea" | "slack"; label: string; help: string }[] = [
  { format: "hagane", label: "Hagane", help: "Hagane's own events, as its API lists them." },
  { format: "github", label: "GitHub", help: "For tools that read GitHub's webhooks. Events GitHub has no equivalent of aren't sent." },
  { format: "gitea", label: "Gitea", help: "For tools that read Gitea's or Forgejo's webhooks. Events Gitea has no equivalent of aren't sent." },
  {
    format: "slack",
    label: "Slack",
    help: "A Slack incoming webhook's URL (Mattermost's and Rocket.Chat's work too): a message for pushes, pull requests and issues opened or closed, comments, reviews, releases and finished runs.",
  },
];

const PATTERN = /^(\*|[a-z][a-z_]*(\.[a-z_]+)*(\.\*)?)$/;

export interface EventChoice {
  all: boolean;
  groups: string[];
  /** Exact types, and families the picker doesn't list. */
  other: string;
}

/** A hook's events as the picker shows them. */
export function toChoice(events: readonly string[]): EventChoice {
  if (events.includes("*")) return { all: true, groups: [], other: "" };
  const known = new Set(EVENT_GROUPS.map((g) => g.pattern));
  return { all: false, groups: events.filter((e) => known.has(e)), other: events.filter((e) => !known.has(e)).join(" ") };
}

/** The picker's choice as the API's list, or the first word it won't take. */
export function fromChoice(c: EventChoice): { events: string[] } | { bad: string } {
  if (c.all) return { events: ["*"] };
  const other = c.other.split(/[\s,]+/).filter(Boolean);
  const bad = other.find((e) => !PATTERN.test(e) || e.length > 100);
  if (bad) return { bad };
  const events = [...new Set([...EVENT_GROUPS.map((g) => g.pattern).filter((p) => c.groups.includes(p)), ...other])];
  return { events };
}

/** "Pushes, Pull requests and 2 more", or "Everything". */
export function describeEvents(events: readonly string[]): string {
  if (events.includes("*")) return "Everything";
  const names = events.map((e) => EVENT_GROUPS.find((g) => g.pattern === e)?.label ?? e);
  return names.length <= 3 ? names.join(", ") : `${names.slice(0, 2).join(", ")} and ${names.length - 2} more`;
}
