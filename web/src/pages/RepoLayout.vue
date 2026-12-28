<script setup lang="ts">
// The repo header (owner / name, badges, tabs) around every repo page. It
// loads the repo once and provides it to the page below.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import ForkButton from "@/components/ForkButton.vue";
import StarRepo from "@/components/StarRepo.vue";
import Loading from "@/components/Loading.vue";
import OverrideBanner from "@/components/overrides/OverrideBanner.vue";
import WatchRepo from "@/components/WatchRepo.vue";
import { actionsLink, activityLink, advisoriesLink, agentTasksLink, branchesLink, forksLink, graphLink, issuesLink, ownerLink, packagesLink, param, pullsLink, repoLink, repoProjectsLink, settingsLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { provideRepo } from "@/lib/repo";
import { session } from "@/lib/session";
import { SETTINGS_PERMS } from "@/lib/settings";

const route = useRoute();
const ref = computed(() => ({ owner: param(route.params.owner), repo: param(route.params.repo) }));
const repo = useLoad(ref, () => call(api.GET("/repos/{owner}/{repo}", { params: { path: ref.value } })));
provideRepo({ ref, repo });

const codeActive = computed(() => ["repo", "tree", "blob", "blame", "commits", "commit", "new-file", "edit-file", "delete-file", "upload-files", "releases", "release", "new-release", "edit-release"].includes(String(route.name)));
const settingsActive = computed(() => String(route.name).startsWith("settings"));
const canSettings = computed(() => SETTINGS_PERMS.some((p) => repo.data?.viewer_permissions?.includes(p)));
const canFork = computed(() => !!repo.data?.viewer_permissions?.includes("repo.fork"));
const canIssues = computed(() => !!repo.data?.viewer_permissions?.includes("repo.issues.read"));
const issuesActive = computed(() => ["issues", "issue", "new-issue", "labels", "milestones"].includes(String(route.name)));
const canPulls = computed(() => !!repo.data?.viewer_permissions?.includes("repo.pulls.read"));
const pullsActive = computed(() => ["pulls", "pull", "pull-commits", "pull-files", "merge-queue"].includes(String(route.name)));
const projectsActive = computed(() => route.name === "repo-projects");
const canActions = computed(() => !!repo.data?.viewer_permissions?.includes("repo.actions.read"));
const canTasks = computed(() => !!repo.data?.viewer_permissions?.includes("repo.agenttasks.read"));
const tasksActive = computed(() => ["agent-tasks", "agent-task"].includes(String(route.name)));
const actionsActive = computed(() => ["actions", "run", "actions-trusted", "actions-caches"].includes(String(route.name)));
// The repo a fork was made from, when the viewer can see it.
const upstream = useLoad(
  () => repo.data?.fork_of,
  () =>
    repo.data?.fork_of
      ? call(api.GET("/repositories/{repo_id}", { params: { path: { repo_id: repo.data.fork_of } } })).catch(() => undefined)
      : Promise.resolve(undefined),
);
const canPackages = computed(() => !!repo.data?.package_name && !!repo.data.viewer_permissions?.includes("repo.packages.read"));
const packagesActive = computed(() => ["packages", "package", "package-version"].includes(String(route.name)));
const visibility = { private: "Private", internal: "Internal", limited: "Limited", public: "" } as const;
const canCode = computed(() => !!repo.data?.viewer_permissions?.includes("repo.contents.read"));
const graphActive = computed(() => String(route.name).startsWith("graph"));
const branchesActive = computed(() => ["branches", "compare"].includes(String(route.name)));
const wikiActive = computed(() => route.name === "wiki");
const securityActive = computed(() => ["advisories", "advisory", "new-advisory"].includes(String(route.name)));
const activityActive = computed(() => route.name === "repo-activity" || route.name === "repo-contributors");
</script>

<template>
  <div class="repo-layout">
    <div class="repo-header">
      <div class="container">
        <div class="title-row">
          <Icon :name="repo.data?.visibility === 'private' ? 'lock' : 'repo'" :size="24" class="secondary" />
          <h1 class="title">
            <RouterLink :to="ownerLink(ref.owner)" class="link-plain">{{ ref.owner }}</RouterLink>
            <span class="slash">/</span>
            <RouterLink :to="repoLink(ref)" class="link-plain strong">{{ ref.repo }}</RouterLink>
          </h1>
          <template v-if="repo.data">
            <span v-if="visibility[repo.data.visibility]" class="tag tag-outline">{{ visibility[repo.data.visibility] }}</span>
            <span v-if="repo.data.archived" class="tag tag-outline">Archived</span>
            <span v-if="repo.data.is_template" class="tag tag-outline">Template</span>
            <RouterLink
              v-if="upstream.data"
              :to="repoLink({ owner: upstream.data.owner.login, repo: upstream.data.name })"
              class="tag tag-outline link-plain"
              :title="`Forked from ${upstream.data.full_name}`"
            >
              <Icon name="repo-forked" :size="12" />Fork of {{ upstream.data.full_name }}
            </RouterLink>
            <span v-else-if="repo.data.fork_of" class="tag tag-outline"><Icon name="repo-forked" :size="12" />Fork</span>
            <span class="spacer" />
            <WatchRepo v-if="session.user?.kind === 'user'" :repo="ref" />
            <StarRepo :repo="ref" />
            <RouterLink :to="forksLink(ref)" class="btn btn-small" :aria-current="route.name === 'forks' ? 'page' : undefined" title="Forks of this repository">
              <Icon name="repo-forked" />Forks
            </RouterLink>
            <RouterLink
              v-if="repo.data.is_template && session.user?.kind === 'user'"
              :to="{ name: 'new-repo', query: { template: repo.data.full_name } }"
              class="btn btn-small btn-primary"
            >
              Use this template
            </RouterLink>
            <ForkButton v-if="canFork" :repo="repo.data" />
          </template>
        </div>
        <nav class="tabs" aria-label="Repository">
          <RouterLink :to="repoLink(ref)" class="tab" :class="{ active: codeActive }" :aria-current="codeActive ? 'page' : undefined">
            <Icon name="code" />Code
          </RouterLink>
          <RouterLink v-if="canIssues" :to="issuesLink(ref)" class="tab" :class="{ active: issuesActive }" :aria-current="issuesActive ? 'page' : undefined">
            <Icon name="issue-opened" />Issues
          </RouterLink>
          <RouterLink v-if="canPulls" :to="pullsLink(ref)" class="tab" :class="{ active: pullsActive }" :aria-current="pullsActive ? 'page' : undefined">
            <Icon name="git-pull-request" />Pull requests
          </RouterLink>
          <RouterLink :to="repoProjectsLink(ref)" class="tab" :class="{ active: projectsActive }" :aria-current="projectsActive ? 'page' : undefined">
            <Icon name="project" />Projects
          </RouterLink>
          <RouterLink v-if="canActions" :to="actionsLink(ref)" class="tab" :class="{ active: actionsActive }" :aria-current="actionsActive ? 'page' : undefined">
            <Icon name="workflow" />Actions
          </RouterLink>
          <RouterLink v-if="canTasks" :to="agentTasksLink(ref)" class="tab" :class="{ active: tasksActive }" :aria-current="tasksActive ? 'page' : undefined">
            <Icon name="cpu" />Tasks
          </RouterLink>
          <RouterLink v-if="canCode" :to="graphLink(ref)" class="tab" :class="{ active: graphActive }" :aria-current="graphActive ? 'page' : undefined">
            <Icon name="graph" />Graph
          </RouterLink>
          <RouterLink v-if="canCode" :to="advisoriesLink(ref)" class="tab" :class="{ active: securityActive }" :aria-current="securityActive ? 'page' : undefined">
            <Icon name="shield" />Security
          </RouterLink>
          <RouterLink v-if="canPackages" :to="packagesLink(ref)" class="tab" :class="{ active: packagesActive }" :aria-current="packagesActive ? 'page' : undefined">
            <Icon name="package" />Packages
          </RouterLink>
          <RouterLink v-if="canCode" :to="{ name: 'wiki', params: { owner: ref.owner, repo: ref.repo } }" class="tab" :class="{ active: wikiActive }" :aria-current="wikiActive ? 'page' : undefined">
            <Icon name="book" />Wiki
          </RouterLink>
          <RouterLink :to="branchesLink(ref)" class="tab" :class="{ active: branchesActive }" :aria-current="branchesActive ? 'page' : undefined">
            <Icon name="git-branch" />Branches
          </RouterLink>
          <RouterLink :to="activityLink(ref)" class="tab" :class="{ active: activityActive }" :aria-current="activityActive ? 'page' : undefined">
            <Icon name="pulse" />Activity
          </RouterLink>
          <RouterLink v-if="canSettings" :to="settingsLink(ref)" class="tab" :class="{ active: settingsActive }" :aria-current="settingsActive ? 'page' : undefined">
            <Icon name="gear" />Settings
          </RouterLink>
        </nav>
      </div>
    </div>
    <div v-if="repo.error" class="container page">
      <ErrorState :error="repo.error" />
    </div>
    <div v-else-if="!repo.data" class="container page"><Loading /></div>
    <template v-else>
      <OverrideBanner v-if="canIssues" :repo="ref" />
      <div v-if="repo.data.restore_incomplete" class="container restore-banner" role="status">
        <div class="banner">
          <Icon name="alert" class="text-attention" />
          <p>
            <strong>Restored without its code:</strong> after a restore, this repository's code couldn't be brought back to the same moment
            as the rest. Its issues and settings are here; its code may be missing or behind. Push it again if you have a copy.
          </p>
        </div>
      </div>
      <RouterView />
    </template>
  </div>
</template>

<style scoped>
.restore-banner {
  margin-top: var(--space-3);
}

.restore-banner .banner {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
  padding: var(--space-2) var(--space-3);
  border: 1px solid var(--color-attention-text);
  border-radius: var(--radius-default);
}

.repo-header {
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.spacer {
  flex: 1;
}

.title-row {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
  padding-top: 18px;
  padding-bottom: 6px;
}

.title {
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-regular);
  line-height: var(--line-height-lg);
  overflow-wrap: anywhere;
}

.slash {
  padding: 0 4px;
}
</style>
