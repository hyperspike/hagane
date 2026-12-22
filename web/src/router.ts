// URLs follow Forgejo's shape where it is unambiguous: /{owner},
// /{owner}/{repo}, and under the repo tree/, blob/, blame/ and commits/ (each
// with one :ref segment, so a ref holding "/" is %2F-encoded), commit/{sha},
// branches and compare.
import { createRouter, createWebHistory } from "vue-router";

export const router = createRouter({
  history: createWebHistory(),
  routes: [
    { path: "/", name: "home", component: () => import("@/pages/HomePage.vue") },
    { path: "/login", name: "login", component: () => import("@/pages/LoginPage.vue") },
    { path: "/new", name: "new-repo", component: () => import("@/pages/NewRepoPage.vue") },
    { path: "/approvals", name: "approvals", component: () => import("@/pages/ApprovalsPage.vue") },
    { path: "/approvals/:id", name: "approval", component: () => import("@/pages/ApprovalPage.vue") },
    { path: "/settings/git", name: "user-git", component: () => import("@/pages/GitTokenPage.vue") },
    { path: "/settings/keys", name: "user-keys", component: () => import("@/pages/SigningKeysPage.vue") },
    { path: "/organizations/new", name: "new-org", component: () => import("@/pages/NewOrgPage.vue") },
    {
      path: "/organizations/:org/settings",
      component: () => import("@/pages/org/OrgSettingsLayout.vue"),
      children: [
        { path: "", name: "org-settings", component: () => import("@/pages/org/OrgGeneral.vue") },
        { path: "members", name: "org-members", component: () => import("@/pages/org/OrgMembers.vue") },
        { path: "teams", name: "org-teams", component: () => import("@/pages/org/OrgTeams.vue") },
        { path: "teams/:team", name: "org-team", component: () => import("@/pages/org/OrgTeam.vue") },
        { path: "bots", name: "org-bots", component: () => import("@/pages/org/OrgBots.vue") },
        { path: "bots/:login", name: "org-bot", component: () => import("@/pages/org/OrgBot.vue") },
        { path: "agents", name: "org-agents", component: () => import("@/pages/org/OrgAgents.vue") },
        { path: "agents/:login", name: "org-agent", component: () => import("@/pages/org/OrgAgent.vue") },
        { path: "rules", name: "org-rules", component: () => import("@/pages/org/OrgRules.vue") },
        { path: "rules/new", name: "org-rule-new", component: () => import("@/pages/org/OrgRule.vue") },
        { path: "rules/:id", name: "org-rule", component: () => import("@/pages/org/OrgRule.vue") },
        { path: "runners", name: "org-runners", component: () => import("@/pages/org/OrgRunners.vue") },
        { path: "secrets", name: "org-secrets", component: () => import("@/pages/org/OrgActionsValues.vue") },
        { path: "hooks", name: "org-hooks", component: () => import("@/pages/org/OrgHooks.vue") },
        { path: "hooks/new", name: "org-hook-new", component: () => import("@/pages/org/OrgHook.vue") },
        { path: "hooks/:id", name: "org-hook", component: () => import("@/pages/org/OrgHook.vue") },
        { path: "audit", name: "org-audit", component: () => import("@/pages/org/OrgAudit.vue") },
      ],
    },
    { path: "/:owner", name: "owner", component: () => import("@/pages/OwnerPage.vue") },
    {
      path: "/:owner/:repo",
      component: () => import("@/pages/RepoLayout.vue"),
      children: [
        { path: "", name: "repo", component: () => import("@/pages/TreePage.vue") },
        { path: "tree/:ref/:path*", name: "tree", component: () => import("@/pages/TreePage.vue") },
        { path: "blob/:ref/:path+", name: "blob", component: () => import("@/pages/BlobPage.vue") },
        { path: "blame/:ref/:path+", name: "blame", component: () => import("@/pages/BlamePage.vue") },
        { path: "commits/:ref/:path*", name: "commits", component: () => import("@/pages/HistoryPage.vue") },
        { path: "commit/:sha([0-9a-f]{40}|[0-9a-f]{64})", name: "commit", component: () => import("@/pages/CommitPage.vue") },
        { path: "branches", name: "branches", component: () => import("@/pages/BranchesPage.vue") },
        { path: "compare", name: "compare", component: () => import("@/pages/ComparePage.vue") },
        { path: "issues", name: "issues", component: () => import("@/pages/IssuesPage.vue") },
        { path: "issues/new", name: "new-issue", component: () => import("@/pages/NewIssuePage.vue") },
        { path: "issues/:number(\\d+)", name: "issue", component: () => import("@/pages/IssuePage.vue") },
        { path: "pulls", name: "pulls", component: () => import("@/pages/PullsPage.vue") },
        { path: "pulls/:number(\\d+)", name: "pull", component: () => import("@/pages/PullPage.vue") },
        { path: "pulls/:number(\\d+)/commits", name: "pull-commits", component: () => import("@/pages/PullPage.vue") },
        { path: "pulls/:number(\\d+)/conflicts", name: "pull-conflicts", component: () => import("@/pages/ConflictsPage.vue") },
        { path: "pulls/:number(\\d+)/files", name: "pull-files", component: () => import("@/pages/PullPage.vue") },
        { path: "labels", name: "labels", component: () => import("@/pages/LabelsPage.vue") },
        { path: "milestones", name: "milestones", component: () => import("@/pages/MilestonesPage.vue") },
        { path: "actions", name: "actions", component: () => import("@/pages/ActionsPage.vue") },
        { path: "actions/trusted", name: "actions-trusted", component: () => import("@/pages/ActionsTrustedPage.vue") },
        { path: "actions/runs/:number(\\d+)", name: "run", component: () => import("@/pages/RunPage.vue") },
        { path: "queue", name: "merge-queue", component: () => import("@/pages/QueuePage.vue") },
        {
          path: "settings",
          component: () => import("@/pages/SettingsLayout.vue"),
          children: [
            { path: "", name: "settings", component: () => import("@/pages/SettingsPage.vue") },
            { path: "rules", name: "settings-rules", component: () => import("@/pages/RulesPage.vue") },
            { path: "rules/new", name: "settings-rule-new", component: () => import("@/pages/RulePage.vue") },
            { path: "rules/:id", name: "settings-rule", component: () => import("@/pages/RulePage.vue") },
            { path: "runners", name: "settings-runners", component: () => import("@/pages/RunnersPage.vue") },
            { path: "secrets", name: "settings-secrets", component: () => import("@/pages/ActionsValuesPage.vue") },
            { path: "hooks", name: "settings-hooks", component: () => import("@/pages/HooksPage.vue") },
            { path: "hooks/new", name: "settings-hook-new", component: () => import("@/pages/HookPage.vue") },
            { path: "hooks/:id", name: "settings-hook", component: () => import("@/pages/HookPage.vue") },
          ],
        },
      ],
    },
    { path: "/:rest(.*)*", name: "not-found", component: () => import("@/pages/NotFoundPage.vue") },
  ],
  scrollBehavior(to, from, saved) {
    if (saved) return saved;
    if (to.hash) return { el: to.hash, top: 80 };
    if (to.path !== from.path) return { top: 0 };
    return false;
  },
});
