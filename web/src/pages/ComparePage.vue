<script setup lang="ts">
// Head against base (three-dot): the commits head adds, then the files.
import { computed, reactive, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { FileDiff } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import DiffFile from "@/components/DiffFile.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RefSelector from "@/components/RefSelector.vue";
import RelTime from "@/components/RelTime.vue";
import { plural, shortSha } from "@/lib/format";
import { commitLink, compareLink } from "@/lib/links";
import { ApiError, call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const q = (v: unknown) => (typeof v === "string" && v ? v : undefined);
const base = computed(() => q(route.query.base) ?? repo.data!.default_branch);
const head = computed(() => q(route.query.head) ?? base.value);

const view = useLoad(
  () => [repoRef.value, base.value, head.value],
  () => call(api.GET("/repos/{owner}/{repo}/compare", { params: { path: repoRef.value, query: { base: base.value, head: head.value } } })),
);

const files = reactive({ items: [] as FileDiff[], next: undefined as string | undefined, loading: false, error: undefined as ApiError | undefined });
async function loadFiles(cursor?: string) {
  const v = view.data;
  if (!v || v.files.length === 0) return;
  files.loading = true;
  try {
    const p = await call(
      api.GET("/repos/{owner}/{repo}/compare/files", {
        params: { path: repoRef.value, query: { base_id: v.diff_base_id ?? v.base_id, head_id: v.head_id, limit: 50, highlight: true, ...(cursor ? { cursor } : {}) } },
      }),
    );
    if (view.data !== v) return;
    files.items.push(...p.files);
    files.next = p.next_cursor ?? undefined;
  } catch (e) {
    files.error = e instanceof ApiError ? e : undefined;
  } finally {
    files.loading = false;
  }
}
watch(
  () => view.data,
  () => {
    Object.assign(files, { items: [], next: undefined, error: undefined });
    void loadFiles();
  },
);
</script>

<template>
  <div class="container page stack">
    <div class="pickers">
      <Icon name="git-compare" class="secondary" />
      <span class="secondary">base:</span>
      <RefSelector :repo="repoRef" :current="base" :to="(r) => compareLink(repoRef, r, head)" />
      <Icon name="arrow-left" class="secondary" />
      <span class="secondary">compare:</span>
      <RefSelector :repo="repoRef" :current="head" :to="(r) => compareLink(repoRef, base, r)" />
    </div>
    <ErrorState v-if="view.error" :error="view.error" />
    <Loading v-else-if="!view.data" />
    <template v-else>
      <p v-if="view.data.ahead === 0" class="box box-empty">
        There isn't anything to compare: {{ head }} has no commits that {{ base }} lacks.
      </p>
      <template v-else>
        <p class="secondary">
          <span class="strong">{{ head }}</span> is {{ plural(view.data.ahead, "commit") }} ahead of
          <span class="strong">{{ base }}</span><template v-if="view.data.behind">, and {{ plural(view.data.behind, "commit") }} behind</template>.
        </p>
        <section class="box" aria-labelledby="commits-h">
          <header class="box-header"><h2 id="commits-h" class="h">{{ plural(view.data.commits.length, "commit") }}{{ view.data.commits_truncated ? "+" : "" }}</h2></header>
          <ul class="list">
            <li v-for="c in view.data.commits" :key="c.id" class="box-row">
              <Avatar :name="c.author.name" :size="20" />
              <span class="strong author">{{ c.author.name }}</span>
              <RouterLink :to="commitLink(repoRef, c.id)" class="link-plain ellipsis">{{ c.subject }}</RouterLink>
              <span class="spacer" />
              <RouterLink :to="commitLink(repoRef, c.id)" class="sha">{{ shortSha(c.id) }}</RouterLink>
              <RelTime :at="c.committer.date" class="muted when hide-mobile" />
            </li>
          </ul>
        </section>
        <p class="summary">
          <span class="strong">{{ plural(view.data.files.length, "changed file") }}</span> with
          <span class="add">{{ plural(view.data.additions, "addition") }}</span> and
          <span class="del">{{ plural(view.data.deletions, "deletion") }}</span>
        </p>
        <ErrorState v-if="files.error" :error="files.error" />
        <DiffFile v-for="f in files.items" :key="f.path" :repo="repoRef" :file="f" :head-id="view.data.head_id" />
        <Loading v-if="files.loading && files.items.length === 0" />
        <LoadMore v-if="files.next" :loading="files.loading" @more="loadFiles(files.next)" />
      </template>
    </template>
  </div>
</template>

<style scoped>
.pickers {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
  padding: var(--space-3);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-header);
}

.h {
  font-size: var(--font-size-base);
  font-weight: var(--font-weight-medium);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
  background: var(--color-surface-page);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.author,
.when {
  white-space: nowrap;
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
