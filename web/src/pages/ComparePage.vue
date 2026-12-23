<script setup lang="ts">
// Head against base (three-dot): the commits head adds, then the files.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { FileDiff } from "@/api/types";
import MarkdownInput from "@/components/MarkdownInput.vue";
import Avatar from "@/components/Avatar.vue";
import DiffFile from "@/components/DiffFile.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RefSelector from "@/components/RefSelector.vue";
import RelTime from "@/components/RelTime.vue";
import { plural, shortSha } from "@/lib/format";
import { commitLink, compareLink, graphCompareLink, pullLink } from "@/lib/links";
import { callSettled, failure } from "@/lib/mutate";
import { ApiError, call, useLoad } from "@/lib/load";
import { useGraphBranches } from "@/lib/graphref";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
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

// Opening a pull request from what is compared: both must be branches.
const canOpen = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.pulls.create") && head.value !== base.value);
const branchNames = ref<Set<string>>(new Set());
watch(
  canOpen,
  async (ok) => {
    if (!ok || branchNames.value.size) return;
    const p = await call(api.GET("/repos/{owner}/{repo}/branches", { params: { path: repoRef.value, query: { limit: 100 } } }));
    branchNames.value = new Set(p.items.map((b) => b.name));
  },
  { immediate: true },
);
// When both sides have code graphs, what head would do to base's graph.
const graphs = useGraphBranches();
const bothGraphs = computed(() => {
  const refs = new Set((graphs.data?.branches ?? []).map((b) => b.ref));
  return head.value !== base.value && refs.has(base.value) && refs.has(head.value);
});
const graphCompare = computed(() =>
  graphCompareLink(repoRef.value, "", { base: base.value === repo.data!.default_branch ? undefined : base.value, head: head.value }),
);
// ?open=1 is the file editor's, sending a branch it just made: both are
// branches, and the form opens by itself.
const opening = computed(() => route.query.open === "1");
const bothBranches = computed(() => opening.value || (branchNames.value.has(base.value) && branchNames.value.has(head.value)));
const pr = reactive({ open: false, title: "", body: "", draft: false, busy: false, error: "" });
async function startPR() {
  const first = view.data?.commits.at(-1);
  pr.title = view.data?.commits.length === 1 && first ? first.subject : head.value.replace(/[-_/]+/g, " ");
  pr.open = true;
  if (pr.body) return;
  // The repo's template, unless something was written meanwhile.
  const t = await call(api.GET("/repos/{owner}/{repo}/templates", { params: { path: repoRef.value } })).catch(() => undefined);
  if (!pr.body) pr.body = t?.pull_request?.body ?? "";
}
watch(
  () => opening.value && canOpen.value && !!view.data,
  (ok) => ok && !pr.open && void startPR(),
  { immediate: true },
);
async function openPR() {
  pr.busy = true;
  pr.error = "";
  try {
    const p = await callSettled(
      api.POST("/repos/{owner}/{repo}/pulls", {
        params: { path: repoRef.value },
        body: { title: pr.title.trim(), head: head.value, base: base.value, draft: pr.draft, ...(pr.body.trim() ? { body: pr.body } : {}) },
      }),
    );
    await router.push(pullLink(repoRef.value, p.number));
  } catch (e) {
    pr.error = failure(e);
  } finally {
    pr.busy = false;
  }
}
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
      <span class="spacer" />
      <RouterLink v-if="bothGraphs" :to="graphCompare" class="btn btn-small" title="What these changes do to the code graph: impact, dependents, rules">
        <Icon name="graph" />Compare graphs
      </RouterLink>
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
        <div v-if="canOpen && bothBranches && !pr.open" class="open-pr">
          <button type="button" class="btn btn-primary" @click="startPR"><Icon name="git-pull-request" />Open a pull request</button>
        </div>
        <form v-if="pr.open" class="box pr-form" @submit.prevent="openPR">
          <h2 class="h">Open a pull request to merge {{ head }} into {{ base }}</h2>
          <div class="field">
            <label for="pr-title">Title</label>
            <input id="pr-title" v-model="pr.title" class="input" required maxlength="256" />
          </div>
          <div class="field">
            <label for="pr-body">Description</label>
            <MarkdownInput id="pr-body" v-model="pr.body" rows="8" placeholder="Markdown is supported" />
          </div>
          <label class="choice"><input v-model="pr.draft" type="checkbox" /><span><strong>Draft</strong> <span class="help">Not ready to merge yet.</span></span></label>
          <div class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="pr.busy || !pr.title.trim()">Open pull request</button>
            <button type="button" class="btn" @click="pr.open = false">Cancel</button>
            <p v-if="pr.error" class="text-danger" role="alert">{{ pr.error }}</p>
          </div>
        </form>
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
.open-pr {
  display: flex;
  justify-content: flex-end;
}

.pr-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
}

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
