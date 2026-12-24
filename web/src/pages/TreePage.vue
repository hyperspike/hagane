<script setup lang="ts">
// The repo home (at the root, with the summary bar and README) and the
// tree page for any directory.
import { computed, reactive, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { GitCommit, TreeEntry } from "@/api/types";
import Breadcrumb from "@/components/Breadcrumb.vue";
import CloneUrl from "@/components/CloneUrl.vue";
import CommitBar from "@/components/CommitBar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import ReadmeBox from "@/components/ReadmeBox.vue";
import LanguageBar from "@/components/LanguageBar.vue";
import RefSelector from "@/components/RefSelector.vue";
import RelTime from "@/components/RelTime.vue";
import type { IconName } from "@/icons.gen";
import { plural } from "@/lib/format";
import { archiveURL, blobLink, branchesLink, commitLink, fileActionLink, historyLink, releasesLink, param, treeLink } from "@/lib/links";
import { mayEdit } from "@/lib/edit";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const gitRef = computed(() => param(route.params.ref) || repo.data!.default_branch);
const path = computed(() => param(route.params.path));
const isRoot = computed(() => path.value === "");
// Only the URLs there are: the props are optional, never undefined.
const cloneProps = computed(() => ({
  ...(repo.data?.clone_url ? { https: repo.data.clone_url } : {}),
  ...(repo.data?.ssh_url ? { ssh: repo.data.ssh_url } : {}),
}));

const fetchPage = (cursor?: string) =>
  call(
    api.GET("/repos/{owner}/{repo}/tree", {
      params: {
        path: repoRef.value,
        query: {
          ref: gitRef.value,
          ...(path.value ? { path: path.value } : {}),
          ...(isRoot.value && !cursor ? { count_commits: true } : {}),
          ...(cursor ? { cursor } : {}),
        },
      },
    }),
  );

const tree = useLoad(() => [repoRef.value, gitRef.value, path.value], () => fetchPage());

// Later pages of entries, and every commit any page names.
const extra = reactive({ entries: [] as TreeEntry[], commits: new Map<string, GitCommit>(), next: undefined as string | undefined, loading: false });
watch(
  () => tree.data,
  (t) => {
    extra.entries = [];
    extra.commits = new Map((t?.commits ?? []).map((c) => [c.id, c]));
    extra.next = t?.next_cursor ?? undefined;
  },
);
async function more() {
  if (!extra.next || extra.loading) return;
  extra.loading = true;
  try {
    const p = await fetchPage(extra.next);
    extra.entries.push(...p.entries);
    for (const c of p.commits) extra.commits.set(c.id, c);
    extra.next = p.next_cursor ?? undefined;
  } finally {
    extra.loading = false;
  }
}

const entries = computed(() => [...(tree.data?.entries ?? []), ...extra.entries]);
const latest = computed(() => (tree.data ? extra.commits.get(tree.data.path_commit_id) : undefined));
const parentPath = computed(() => path.value.split("/").slice(0, -1).join("/"));

const icon = (e: TreeEntry): IconName =>
  e.type === "tree" ? "file-directory-fill" : e.type === "submodule" ? "file-submodule" : e.type === "symlink" ? "file-symlink-file" : "file";
const link = (e: TreeEntry) => (e.type === "tree" ? treeLink(repoRef.value, gitRef.value, e.path) : blobLink(repoRef.value, gitRef.value, e.path));
// A repo with no branches has no tree: say so rather than "not found".
const empty = useLoad(
  () => (isRoot.value && !!tree.error && [404, 409].includes(tree.error.status) ? repoRef.value : ""),
  async (): Promise<boolean> =>
    isRoot.value && !!tree.error && (await call(api.GET("/repos/{owner}/{repo}/branches", { params: { path: repoRef.value, query: { limit: 1 } } }))).items.length === 0,
);
const editable = computed(() => mayEdit(repo.data, gitRef.value));
</script>

<template>
  <div class="container page stack">
    <template v-if="isRoot && repo.data">
      <div v-if="repo.data.description || repo.data.topics?.length" class="about stack">
        <p v-if="repo.data.description" class="description">{{ repo.data.description }}</p>
        <div v-if="repo.data.topics?.length" class="row">
          <span v-for="t in repo.data.topics" :key="t" class="tag">{{ t }}</span>
        </div>
      </div>
      <div class="box summary">
        <RouterLink :to="historyLink(repoRef, gitRef)" class="item link-plain">
          <Icon name="history" />
          <template v-if="tree.data?.commit_count !== undefined">
            <span class="strong">{{ tree.data.commit_count.toLocaleString("en") }}{{ tree.data.commit_count_truncated ? "+" : "" }}</span>
            {{ tree.data.commit_count === 1 ? "commit" : "commits" }}
          </template>
          <template v-else>Commits</template>
        </RouterLink>
        <RouterLink :to="branchesLink(repoRef)" class="item link-plain"><Icon name="git-branch" />Branches</RouterLink>
        <RouterLink :to="releasesLink(repoRef)" class="item link-plain"><Icon name="tag" />Releases</RouterLink>
        <span v-if="tree.data" class="item download">
          <Icon name="download" /><span class="hide-mobile">Download</span>
          <a :href="archiveURL(repoRef, gitRef, 'zip')" download :aria-label="`Download ${gitRef} as a zip`">zip</a>
          <a :href="archiveURL(repoRef, gitRef, 'tar.gz')" download :aria-label="`Download ${gitRef} as a tar.gz`">tar.gz</a>
        </span>
      </div>
      <LanguageBar v-if="tree.data" :repo="repoRef" :git-ref="gitRef" />
    </template>

    <div class="toolbar">
      <RefSelector :repo="repoRef" :current="gitRef" :default-branch="repo.data?.default_branch" :to="(r) => treeLink(repoRef, r, path)" />
      <Breadcrumb v-if="!isRoot" :repo="repoRef" :git-ref="gitRef" :path="path" />
      <div v-if="editable" class="btn-group">
        <RouterLink :to="fileActionLink('new-file', repoRef, gitRef, path)" class="btn btn-small"><Icon name="plus" />New file</RouterLink>
        <RouterLink v-if="tree.data" :to="fileActionLink('upload-files', repoRef, gitRef, path)" class="btn btn-small">Upload files</RouterLink>
      </div>
      <CloneUrl v-if="isRoot && (repo.data?.clone_url || repo.data?.ssh_url)" v-bind="cloneProps" />
    </div>

    <div v-if="empty.data" class="box pad-empty">
      <p class="strong">This repository has no commits yet.</p>
      <p class="secondary">Push a branch to it{{ editable ? ", or make its first file here" : "" }}.</p>
      <RouterLink v-if="editable" :to="fileActionLink('new-file', repoRef, gitRef)" class="btn btn-primary"><Icon name="plus" />New file</RouterLink>
    </div>
    <ErrorState v-else-if="tree.error" :error="tree.error" />
    <Loading v-else-if="tree.loading && !tree.data" />
    <template v-else-if="tree.data">
      <div class="box files">
        <CommitBar v-if="latest" :repo="repoRef" :commit="latest" :history="historyLink(repoRef, gitRef, path)" />
        <table class="file-table">
          <caption class="sr-only">Files in {{ path || repoRef.repo }}</caption>
          <tbody>
            <tr v-if="!isRoot">
              <td colspan="3">
                <RouterLink :to="treeLink(repoRef, gitRef, parentPath)" class="name link-plain" aria-label="Parent directory">
                  <Icon name="arrow-left" class="secondary" />..
                </RouterLink>
              </td>
            </tr>
            <tr v-for="e in entries" :key="e.path">
              <td class="name-cell">
                <span class="name">
                  <Icon :name="icon(e)" :class="e.type === 'tree' ? 'dir-icon' : 'secondary'" />
                  <span v-if="e.type === 'submodule'" class="ellipsis">{{ e.name }} @ <span class="mono">{{ e.id.slice(0, 7) }}</span></span>
                  <RouterLink v-else :to="link(e)" class="link-plain ellipsis">{{ e.name }}</RouterLink>
                </span>
              </td>
              <td class="message hide-mobile">
                <RouterLink v-if="e.last_commit_id && extra.commits.get(e.last_commit_id)" :to="commitLink(repoRef, e.last_commit_id)" class="secondary ellipsis block">
                  {{ extra.commits.get(e.last_commit_id)!.subject }}
                </RouterLink>
              </td>
              <td class="when muted">
                <RelTime v-if="e.last_commit_id && extra.commits.get(e.last_commit_id)" :at="extra.commits.get(e.last_commit_id)!.committer.date" />
              </td>
            </tr>
          </tbody>
        </table>
        <p v-if="entries.length === 0" class="box-empty">This directory is empty.</p>
        <LoadMore v-if="extra.next" :loading="extra.loading" @more="more" />
        <p v-if="tree.data.last_commits_truncated" class="truncated muted small">Some last commits took too long to find and aren't shown.</p>
      </div>
      <p class="muted small">{{ plural(tree.data.total_entries, "entry", "entries") }}</p>
      <ReadmeBox v-if="tree.data.readme" :file="tree.data.readme" :repo="repoRef" :git-ref="gitRef" />
    </template>
  </div>
</template>

<style scoped>
.description {
  font-size: var(--font-size-lg);
  line-height: var(--line-height-lg);
}

.pad-empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-5);
}

.pad-empty p {
  margin: 0;
}

.summary {
  display: flex;
  justify-content: space-around;
  flex-wrap: wrap;
  gap: var(--space-2);
  padding: 6px 12px;
}

.summary .item {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.files {
  background: var(--color-surface-page);
}

.file-table {
  width: 100%;
  border-collapse: collapse;
  table-layout: fixed;
}

.file-table td {
  height: 37px;
  padding: 0 10px;
  border-top: var(--border-width) solid var(--color-border-default);
}

.name-cell {
  width: 30%;
}

.name {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  min-width: 0;
}

.dir-icon {
  color: var(--color-accent-bg);
}

.message {
  width: auto;
}

.block {
  display: block;
}

.when {
  width: 140px;
  text-align: right;
  white-space: nowrap;
}

.truncated {
  padding: 6px 10px;
  border-top: var(--border-width) solid var(--color-border-default);
}

@media (max-width: 767.98px) {
  .name-cell {
    width: auto;
  }

  .when {
    width: 110px;
  }
}
</style>
