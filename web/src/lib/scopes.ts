// OAuth scopes a user's, bot's or agent's token can be narrowed to, grouped, with
// what each lets it do. The spec's security scheme is the source; a test
// keeps these in step with it.
export const SCOPE_GROUPS: { label: string; scopes: { scope: string; help: string }[] }[] = [
  {
    label: "Code",
    scopes: [
      { scope: "repo:read", help: "Read repositories and code." },
      { scope: "repo:write", help: "Write branches; fork." },
      { scope: "repo:status", help: "Set commit statuses, as CI does, and read the code they are about." },
      { scope: "repo:admin", help: "Administer repositories." },
      { scope: "repo:webhooks", help: "See and manage repositories' webhooks." },
      { scope: "repo:advisories", help: "Read and decide private vulnerability reports and security advisories, and read your own reports." },
    ],
  },
  {
    label: "Issues and pull requests",
    scopes: [
      { scope: "issues:read", help: "Read issues, their comments, labels and milestones." },
      { scope: "issues:confidential", help: "Read confidential issues. No other scope does." },
      { scope: "issues:write", help: "Open, comment on, triage and delete issues." },
      { scope: "pulls:read", help: "Read pull requests, their reviews and conversations, but no issues." },
      { scope: "pulls:write", help: "Open, review, comment on, label and merge pull requests, but no issues." },
    ],
  },
  {
    label: "Organization",
    scopes: [
      { scope: "org:repos", help: "List and create the org's repositories." },
      { scope: "org:members:read", help: "See the org's members." },
      { scope: "org:teams:read", help: "See teams, their members and repositories." },
      { scope: "audit:read", help: "Read the audit logs it may." },
      { scope: "user:read", help: "See who it is signed in as." },
    ],
  },
];
