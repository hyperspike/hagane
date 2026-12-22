<script setup lang="ts">
// A pull request's Impact tab (getPullImpact): what it does to the base
// branch's code graph, shown by ImpactView. Reloaded when the head moves.
import { api } from "@/api/client";
import type { Pull } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import ImpactView from "@/components/graph/ImpactView.vue";
import ReviewTierPanel from "@/components/graph/ReviewTierPanel.vue";
import type { components } from "@/api/schema";
import Loading from "@/components/Loading.vue";
import { isNoGraph } from "@/lib/graph";
import type { RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; pull: Pull; tier?: components["schemas"]["PullReviewTier"] | undefined }>();

const impact = useLoad(
  () => [props.repo, props.pull.number, props.pull.head.sha],
  () => call(api.GET("/repos/{owner}/{repo}/pulls/{number}/impact", { params: { path: { ...props.repo, number: props.pull.number } } })),
);
</script>

<template>
  <ReviewTierPanel v-if="tier" class="pull-impact" :repo="repo" :tier="tier" :base="pull.base.ref" />
  <GraphEmpty v-if="isNoGraph(impact.error)" :branch="pull.base.ref" />
  <ErrorState v-else-if="impact.error" :error="impact.error" />
  <Loading v-else-if="impact.loading && !impact.data" />
  <ImpactView v-else-if="impact.data" class="pull-impact" :repo="repo" :impact="impact.data" />
</template>

<style scoped>
.pull-impact {
  margin-top: var(--space-4);
}
</style>
