<script setup lang="ts">
// A repo's workflow runs, newest first, by status and by what ran them.
import { computed } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { duration, eventWords, refWords, statusClass, statusIcon, statusWords, workflowFile, type RunStatus } from "@/lib/actions";
import { commitLink, pullLink, runLink, treeLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const canApprove = computed(() => !!repo.data?.viewer_permissions?.includes("repo.actions.approve"));
const STATUSES: RunStatus[] = ["waiting", "queued", "running", "success", "failure", "cancelled", "skipped"];
const EVENTS = ["push", "pull_request", "workflow_dispatch", "schedule"];
const q = (k: string) => (typeof route.query[k] === "string" ? (route.query[k] as string) : "");
const status = computed(() => (STATUSES.includes(q("status") as RunStatus) ? (q("status") as RunStatus) : undefined));
const event = computed(() => q("event"));
const runs = usePaged(
  () => `${repoRef.value.owner}/${repoRef.value.repo}?${status.value ?? ""}&${event.value}`,
  (cursor) =>
    call(
      api.GET("/repos/{owner}/{repo}/actions/runs", {
        params: { path: repoRef.value, query: { limit: 25, ...(status.value ? { status: status.value } : {}), ...(event.value ? { event: event.value } : {}), ...(cursor ? { cursor } : {}) } },
      }),
    ),
);
const filter = (k: string, v: string) => void router.replace({ query: { ...route.query, [k]: v || undefined } });
</script>

<template>
  <div class="container page stack">
    <div class="bar">
      <h2 class="h">Workflow runs</h2>
      <div class="filters">
        <RouterLink v-if="canApprove" :to="{ name: 'actions-trusted', params: { owner: repoRef.owner, repo: repoRef.repo } }" class="btn"><Icon name="shield" />Trusted contributors</RouterLink>
        <label for="ar-status" class="sr-only">Status</label>
        <select id="ar-status" class="input" :value="status ?? ''" @change="filter('status', ($event.target as HTMLSelectElement).value)">
          <option value="">Any status</option>
          <option v-for="s in STATUSES" :key="s" :value="s">{{ statusWords[s] }}</option>
        </select>
        <label for="ar-event" class="sr-only">Event</label>
        <select id="ar-event" class="input" :value="event" @change="filter('event', ($event.target as HTMLSelectElement).value)">
          <option value="">Any event</option>
          <option v-for="e in EVENTS" :key="e" :value="e">{{ eventWords(e) }}</option>
        </select>
      </div>
    </div>
    <div class="box">
      <ErrorState v-if="runs.error" :error="runs.error" />
      <Loading v-else-if="runs.loading" />
      <p v-else-if="!runs.items.length" class="box-empty">
        <template v-if="status || event">No runs match.</template>
        <template v-else>No workflow runs yet. Add a workflow under <span class="mono">.github/workflows/</span> or <span class="mono">.forgejo/workflows/</span>, and register a runner.</template>
      </p>
      <ul v-else class="list">
        <li v-for="r in runs.items" :key="r.number" class="run">
          <Icon :name="statusIcon[r.status]" :class="statusClass[r.status]" :aria-label="statusWords[r.status]" role="img" />
          <div class="main">
            <RouterLink :to="runLink(repoRef, r.number)" class="title link-plain">{{ r.name || workflowFile(r.workflow) }}</RouterLink>
            <span class="secondary"> #{{ r.number }}</span>
            <span v-if="r.attempt > 1" class="tag tag-outline">Attempt {{ r.attempt }}</span>
            <p class="small secondary meta">
              {{ workflowFile(r.workflow) }} · {{ eventWords(r.event) }}{{ " " }}
              <template v-if="refWords(r.ref).pull"><RouterLink :to="pullLink(repoRef, refWords(r.ref).pull!)">{{ refWords(r.ref).text }}</RouterLink></template>
              <template v-else-if="refWords(r.ref).branch"
                ><RouterLink :to="treeLink(repoRef, refWords(r.ref).branch!)" class="mono branch">{{ refWords(r.ref).text }}</RouterLink></template
              >
              <template v-else><span class="mono">{{ refWords(r.ref).text }}</span></template>
              · <RouterLink :to="commitLink(repoRef, r.sha)" class="mono">{{ r.sha.slice(0, 7) }}</RouterLink>
              <template v-if="r.actor"> · <Avatar :name="r.actor.login" :src="r.actor.avatar_url" :size="14" /> {{ r.actor.login }}</template>
            </p>
          </div>
          <div class="when small secondary">
            <RelTime :at="r.created_at" />
            <span v-if="r.started_at"><Icon name="clock" :size="12" /> {{ duration(r.started_at, r.finished_at) }}</span>
          </div>
        </li>
      </ul>
    </div>
    <LoadMore v-if="runs.next" :loading="runs.loadingMore" @more="runs.more" />
  </div>
</template>

<style scoped>
.bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: var(--space-3);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.filters {
  display: flex;
  gap: var(--space-2);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.run {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.run + .run {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.run > :first-child {
  margin-top: 3px;
}

.main {
  flex: 1;
  min-width: 0;
}

.title {
  font-weight: var(--font-weight-semibold);
}

.meta {
  margin: var(--space-1) 0 0;
}

.branch {
  padding: 0 4px;
  color: var(--color-text-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

.when {
  display: flex;
  flex-direction: column;
  align-items: flex-end;
  gap: 2px;
  white-space: nowrap;
}

:deep(.running) {
  animation: pulse 1.2s ease-in-out infinite;
}

@keyframes pulse {
  50% {
    opacity: 0.35;
  }
}

@media (prefers-reduced-motion: reduce) {
  :deep(.running) {
    animation: none;
  }
}
</style>
