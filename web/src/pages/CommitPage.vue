<script setup lang="ts">
// A commit: its message, author and parents, then its diff against the
// first parent.
import ChecksList from "@/components/checks/ChecksList.vue";
import LineAnnotations from "@/components/checks/LineAnnotations.vue";
import { place } from "@/lib/annotations";
import { stateClass, stateIcon, summary, useStatus } from "@/lib/statuses";
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import DiffFile from "@/components/DiffFile.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural, shortSha } from "@/lib/format";
import VerifiedBadge from "@/components/VerifiedBadge.vue";
import { commitLink, param, treeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { messageRest } from "@/lib/text";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef } = useRepo();
const sha = computed(() => param(route.params.sha));
const view = useLoad(
  () => [repoRef.value, sha.value],
  () => call(api.GET("/repos/{owner}/{repo}/commits/{sha}", { params: { path: { ...repoRef.value, sha: sha.value }, query: { highlight: true } } })),
);
// The route may name the commit by a short id; checks are by the full one.
const checks = useStatus(() => ({ repo: repoRef.value, sha: view.data?.commit.id }));
// Its check annotations, at their lines where the diff shows them.
const notes = useLoad(
  () => [repoRef.value, view.data?.commit.id],
  async () => {
    const id = view.data?.commit.id;
    if (!id) return null;
    return call(api.GET("/repos/{owner}/{repo}/commits/{sha}/check-annotations", { params: { path: { ...repoRef.value, sha: id } } })).catch(() => null);
  },
);
const placed = computed(() => place(notes.data?.items ?? [], view.data?.files ?? [], !view.data?.files_truncated));
const keys = (path: string) => new Set([...(placed.value.at.get(path)?.keys() ?? [])].map((l) => `right:${l}`));
const totals = computed(() => {
  const files = view.data?.files ?? [];
  return { files: files.length, additions: files.reduce((n, f) => n + f.additions, 0), deletions: files.reduce((n, f) => n + f.deletions, 0) };
});
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="view.error" :error="view.error" />
    <Loading v-else-if="!view.data" />
    <template v-else>
      <section class="box commit">
        <div class="head">
          <h2 class="subject">{{ view.data.commit.subject }}</h2>
          <RouterLink :to="treeLink(repoRef, view.data.commit.id)" class="btn btn-primary">Browse files</RouterLink>
        </div>
        <pre v-if="messageRest(view.data.commit.body)" class="body">{{ messageRest(view.data.commit.body) }}</pre>
        <div class="meta">
          <Avatar :name="view.data.commit.author.name" :size="24" />
          <span><span class="strong">{{ view.data.commit.author.name }}</span> authored <RelTime :at="view.data.commit.author.date" /></span>
          <span v-if="view.data.commit.committer.name !== view.data.commit.author.name" class="secondary">
            · committed by <span class="strong">{{ view.data.commit.committer.name }}</span>
          </span>
          <VerifiedBadge v-if="view.data.commit.verification" :v="view.data.commit.verification" />
          <span v-else-if="view.data.commit.signed" class="tag tag-outline"><Icon name="shield-lock" :size="12" />Signed</span>
          <span class="spacer" />
          <span v-if="view.data.commit.parent_ids.length" class="parents">
            {{ view.data.commit.parent_ids.length > 1 ? "parents" : "parent" }}
            <RouterLink v-for="p in view.data.commit.parent_ids" :key="p" :to="commitLink(repoRef, p)" class="sha">{{ shortSha(p) }}</RouterLink>
          </span>
          <span class="parents">commit <span class="sha">{{ shortSha(view.data.commit.id) }}</span></span>
        </div>
      </section>
      <section v-if="checks.data?.statuses.length" class="box" aria-labelledby="checks-h">
        <h2 id="checks-h" class="box-header checks-h">
          <Icon :name="stateIcon[checks.data.state]" :class="stateClass[checks.data.state]" />
          Checks <span class="secondary small">{{ summary(checks.data) }}</span>
        </h2>
        <div class="checks-body"><ChecksList :statuses="checks.data.statuses" :repo="repoRef" /></div>
      </section>
      <p class="summary">
        <Icon name="file" class="secondary" />
        <span class="strong">{{ plural(totals.files, "changed file") }}</span> with
        <span class="add">{{ plural(totals.additions, "addition") }}</span> and
        <span class="del">{{ plural(totals.deletions, "deletion") }}</span>
      </p>
      <details v-if="placed.elsewhere.length" class="box elsewhere">
        <summary class="box-header">{{ plural(placed.elsewhere.length, "check annotation") }} on lines the diff doesn't show</summary>
        <LineAnnotations :repo="repoRef" :items="placed.elsewhere" show-path />
      </details>
      <DiffFile v-for="f in view.data.files" :key="f.path" :repo="repoRef" :file="f" :head-id="view.data.commit.id" :annotated="keys(f.path)">
        <template #line="{ side, line }">
          <LineAnnotations v-if="side === 'right' && placed.at.get(f.path)?.get(line)" :repo="repoRef" :items="placed.at.get(f.path)!.get(line)!" />
        </template>
      </DiffFile>
      <p v-if="view.data.files_truncated" class="box box-empty">Some files have only their stats listed: the commit is too large to show every patch.</p>
    </template>
  </div>
</template>

<style scoped>
.commit {
  background: var(--color-surface-box-header);
}

.head {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-4);
}

.subject {
  flex: 1;
  font-size: var(--font-size-h3);
  line-height: var(--line-height-lg);
  overflow-wrap: anywhere;
}

.body {
  margin: 0;
  padding: 0 var(--space-4) var(--space-4);
  font-size: var(--font-size-ui-sm);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

.meta {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
  padding: 10px var(--space-4);
  border-top: var(--border-width) solid var(--color-border-default);
  background: var(--color-surface-page);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.parents {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  color: var(--color-text-secondary);
}

.checks-h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-sm);
}

.checks-body {
  padding: var(--space-2) var(--space-4);
}

.summary {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 4px;
}

.add {
  color: var(--color-diff-stat-add);
  font-weight: var(--font-weight-semibold);
}

.del {
  color: var(--color-diff-stat-del);
  font-weight: var(--font-weight-semibold);
}
</style>
