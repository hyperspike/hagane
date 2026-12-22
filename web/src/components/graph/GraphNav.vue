<script setup lang="ts">
// The Graph tab's header: the branch picker (opening on the branches that
// have graphs), the Graph pages, and which commit the graph reflects.
import { computed } from "vue";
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
  graphLink,
  graphPathLink,
  graphRulesLink,
  graphSearchLink,
  type RepoRef,
} from "@/lib/links";
import { useRepo } from "@/lib/repo";

export type GraphPage = "overview" | "search" | "path" | "ask" | "compare" | "rules" | "findings" | "node" | "community";

const props = defineProps<{
  repo: RepoRef;
  gitRef: string;
  defaultBranch?: string | undefined;
  page: GraphPage;
  // Where the branch picker goes: by default the same page on that branch.
  to?: ((ref: string) => RouteLocationRaw) | undefined;
}>();

const branches = useGraphBranches();
const { repo: repoData } = useRepo();
// Findings can name weaknesses not yet fixed: for the repo's writers.
const canFindings = computed(() => !!repoData.data?.viewer_permissions?.includes("repo.findings.read"));
const PAGE_LINKS = {
  overview: graphLink,
  search: graphSearchLink,
  path: graphPathLink,
  ask: graphAskLink,
  compare: graphCompareLink,
  rules: graphRulesLink,
  findings: graphFindingsLink,
} as const;
const graph = computed(() => branches.data?.branches.find((b) => b.ref === props.gitRef));
const pages = computed<{ id: GraphPage; label: string; icon: IconName; to: RouteLocationRaw }[]>(() => [
  { id: "overview", label: "Overview", icon: "graph", to: graphLink(props.repo, props.gitRef) },
  { id: "search", label: "Search", icon: "search", to: graphSearchLink(props.repo, props.gitRef) },
  { id: "path", label: "Path", icon: "arrow-right", to: graphPathLink(props.repo, props.gitRef) },
  { id: "ask", label: "Ask", icon: "comment-discussion", to: graphAskLink(props.repo, props.gitRef) },
  { id: "compare", label: "Compare", icon: "git-compare", to: graphCompareLink(props.repo, "", { head: props.gitRef === props.defaultBranch ? undefined : props.gitRef }) },
  { id: "rules", label: "Rules", icon: "law", to: graphRulesLink(props.repo, props.gitRef) },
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
</style>
