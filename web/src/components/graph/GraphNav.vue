<script setup lang="ts">
// The Graph tab's header: the branch picker (opening on the branches that
// have graphs), the Graph pages, and which commit the graph reflects.
import { computed, onUnmounted, ref, watch } from "vue";
import type { RouteLocationRaw } from "vue-router";
import type { IconName } from "@/icons.gen";
import Icon from "@/components/Icon.vue";
import RefSelector from "@/components/RefSelector.vue";
import RelTime from "@/components/RelTime.vue";
import { shortSha } from "@/lib/format";
import { useGraphBranches } from "@/lib/graphref";
import {
  commitLink,
  graphAskLink,
  graphCompareLink,
  graphFindingsLink,
  graphLicencesLink,
  graphLink,
  graphMapLink,
  graphPathLink,
  graphRulesLink,
  graphSearchLink,
  type RepoRef,
} from "@/lib/links";
import { useRepo } from "@/lib/repo";

export type GraphPage = "overview" | "map" | "search" | "path" | "ask" | "compare" | "rules" | "findings" | "licences" | "node" | "community";

const props = defineProps<{
  repo: RepoRef;
  gitRef: string;
  defaultBranch?: string | undefined;
  page: GraphPage;
  // Where the branch picker goes: by default the same page on that branch.
  to?: ((ref: string) => RouteLocationRaw) | undefined;
}>();

// Read again while this branch's graph is queued or building, to say when
// a newer one is ready.
const round = ref(0);
const branches = useGraphBranches(round);
const { repo: repoData } = useRepo();
// Findings can name weaknesses not yet fixed: for the repo's writers.
const canFindings = computed(() => !!repoData.data?.viewer_permissions?.includes("repo.findings.read"));
const PAGE_LINKS = {
  overview: graphLink,
  map: graphMapLink,
  search: graphSearchLink,
  path: graphPathLink,
  ask: graphAskLink,
  compare: graphCompareLink,
  rules: graphRulesLink,
  findings: graphFindingsLink,
  licences: graphLicencesLink,
} as const;
const graph = computed(() => branches.data?.branches.find((b) => b.ref === props.gitRef));
const build = computed(() => branches.data?.builds?.find((b) => b.ref === props.gitRef));
const shownCommit = ref("");
watch(graph, (g) => g && !shownCommit.value && (shownCommit.value = g.commit_id), { immediate: true });
// A graph newer than the one this page shows has been built.
const newer = computed(() => !!graph.value && !!shownCommit.value && graph.value.commit_id !== shownCommit.value);
let timer: ReturnType<typeof setTimeout> | undefined;
watch(
  () => [build.value?.state, round.value] as const,
  ([s]) => {
    clearTimeout(timer);
    if (s === "queued" || s === "building") timer = setTimeout(() => round.value++, 15000);
  },
  { immediate: true },
);
onUnmounted(() => clearTimeout(timer));
const reload = () => window.location.reload();
// The graph shown is of an earlier commit than the one being built.
const stale = computed(() => !!graph.value && !!build.value?.commit_id && graph.value.commit_id !== build.value.commit_id);
const pages = computed<{ id: GraphPage; label: string; icon: IconName; to: RouteLocationRaw }[]>(() => [
  { id: "overview", label: "Overview", icon: "graph", to: graphLink(props.repo, props.gitRef) },
  { id: "map", label: "Map", icon: "globe", to: graphMapLink(props.repo, props.gitRef) },
  { id: "search", label: "Search", icon: "search", to: graphSearchLink(props.repo, props.gitRef) },
  { id: "path", label: "Path", icon: "arrow-right", to: graphPathLink(props.repo, props.gitRef) },
  { id: "ask", label: "Ask", icon: "comment-discussion", to: graphAskLink(props.repo, props.gitRef) },
  { id: "compare", label: "Compare", icon: "git-compare", to: graphCompareLink(props.repo, "", { head: props.gitRef === props.defaultBranch ? undefined : props.gitRef }) },
  { id: "rules", label: "Rules", icon: "law", to: graphRulesLink(props.repo, props.gitRef) },
  { id: "licences", label: "Licences", icon: "package-dependents", to: graphLicencesLink(props.repo, props.gitRef) },
  ...(canFindings.value ? [{ id: "findings" as const, label: "Findings", icon: "shield" as const, to: graphFindingsLink(props.repo, props.gitRef) }] : []),
]);
const link = (ref: string): RouteLocationRaw => {
  if (props.to) return props.to(ref);
  const p = props.page in PAGE_LINKS ? PAGE_LINKS[props.page as keyof typeof PAGE_LINKS] : graphLink;
  return p(props.repo, ref);
};
</script>

<template>
  <div class="graph-nav">
    <RefSelector :repo="repo" :current="gitRef" :default-branch="defaultBranch" :to="link" :graphs="branches.data?.branches" />
    <nav class="pages" aria-label="Graph">
      <RouterLink v-for="p in pages" :key="p.id" :to="p.to" class="page-link" :aria-current="page === p.id ? 'page' : undefined">
        <Icon :name="p.icon" />{{ p.label }}
      </RouterLink>
    </nav>
    <span v-if="graph" class="muted small built">
      Graph of <RouterLink :to="commitLink(repo, graph.commit_id)" class="sha">{{ shortSha(graph.commit_id) }}</RouterLink>, built
      <RelTime :at="graph.updated_at" />
    </span>
    <p v-if="newer" class="build small" role="status">
      <Icon name="check" :size="12" class="text-success" /> A newer graph of {{ gitRef }} is ready.
      <button type="button" class="btn btn-small" @click="reload">Reload</button>
    </p>
    <p v-else-if="build && !build.commit_id" class="build small" role="status">
      <Icon name="trash" :size="12" class="muted" /> {{ gitRef }} is gone, so its graph is being dropped.
    </p>
    <p v-else-if="build && build.state !== 'failed'" class="build small" role="status">
      <Icon :name="build.state === 'building' ? 'sync' : 'clock'" :size="12" class="muted" :class="{ spin: build.state === 'building' }" />
      {{ build.state === "building" ? "Building the graph of" : "A graph of" }}
      <RouterLink :to="commitLink(repo, build.commit_id)" class="mono">{{ shortSha(build.commit_id) }}</RouterLink>
      {{ build.state === "building" ? "started" : "was queued" }}
      <RelTime :at="build.state === 'building' ? (build.started_at ?? build.queued_at) : build.queued_at" />.
      <template v-if="stale">Until it's built, this is the graph of an earlier commit.</template>
    </p>
    <div v-else-if="build" class="build small" role="alert">
      <p>
        <Icon name="alert" :size="12" class="text-danger" />
        Building the graph of <RouterLink :to="commitLink(repo, build.commit_id)" class="mono">{{ shortSha(build.commit_id) }}</RouterLink> failed
        <template v-if="build.failed_at"><RelTime :at="build.failed_at" /></template>
        after {{ build.attempts === 1 ? "1 attempt" : `${build.attempts} attempts` }}.
        {{ build.attempts >= 6 ? "It waits for the next push." : "It's retried later." }}
        <template v-if="stale">This is the graph of an earlier commit.</template>
      </p>
      <pre v-if="build.last_error" class="mono err">{{ build.last_error }}</pre>
    </div>
  </div>
</template>

<style scoped>
.graph-nav {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-3);
}

.pages {
  display: inline-flex;
  flex-wrap: wrap;
  gap: var(--space-1);
}

.page-link {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  padding: 5px 10px;
  border-radius: var(--radius-default);
  color: var(--color-text-default);
}

.page-link:hover {
  background: var(--color-surface-box-header);
  text-decoration: none;
}

.page-link[aria-current="page"] {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
  box-shadow: inset 0 0 0 var(--border-width) var(--color-border-default);
}

.built {
  margin-left: auto;
}

.build {
  flex-basis: 100%;
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

.build p {
  margin: 0;
}

.build .btn {
  margin-left: var(--space-2);
}

.err {
  margin: var(--space-2) 0 0;
  max-height: 8em;
  overflow: auto;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: 12px;
}

@media (prefers-reduced-motion: no-preference) {
  .spin {
    animation: spin 1.5s linear infinite;
  }
}

@keyframes spin {
  to {
    transform: rotate(360deg);
  }
}
</style>
