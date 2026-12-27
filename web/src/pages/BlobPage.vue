<script setup lang="ts">
// One file at a ref: the latest commit to change it, then its lines.
import { computed, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Breadcrumb from "@/components/Breadcrumb.vue";
import CodeView from "@/components/CodeView.vue";
import CommitBar from "@/components/CommitBar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LfsFile from "@/components/LfsFile.vue";
import FileOutline from "@/components/graph/FileOutline.vue";
import { useGraphBranches } from "@/lib/graphref";
import RefSelector from "@/components/RefSelector.vue";
import { bytes, plural } from "@/lib/format";
import { blameLink, blobLink, fileActionLink, historyLink, param } from "@/lib/links";
import { mayEdit } from "@/lib/edit";
import { parsePointer } from "@/lib/lfs";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";
import { linesOf } from "@/lib/text";
import { isMarkdown, isNotebook } from "@/lib/markdown";
import RenderedFile from "@/components/RenderedFile.vue";
import CsvTable from "@/components/CsvTable.vue";
import { separatorOf } from "@/lib/csv";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const gitRef = computed(() => param(route.params.ref));
const path = computed(() => param(route.params.path));

const blob = useLoad(
  () => [repoRef.value, gitRef.value, path.value],
  () => call(api.GET("/repos/{owner}/{repo}/blob", { params: { path: repoRef.value, query: { ref: gitRef.value, path: path.value, highlight: true } } })),
);
const lines = computed(() => (blob.data && !blob.data.file.binary && blob.data.file.encoding === "utf-8" ? linesOf(blob.data.file.content) : []));
// Markdown shows rendered, and CSV and TSV as a table, unless
// ?display=source asks for the text.
const separator = computed(() => separatorOf(path.value));
const renderable = computed(
  () => !!showable.value && (isNotebook(path.value) || ((isMarkdown(path.value) || !!separator.value) && !blob.data!.file.truncated)),
);
const preview = computed(() => renderable.value && route.query.display !== "source");
// Symbols, from the branch's code graph: offered when the ref is a branch
// that has one. Whether the panel is open is remembered across files.
const graphs = useGraphBranches();
const graphBranch = computed(() => graphs.data?.branches.find((b) => b.ref === gitRef.value));
const OUTLINE_KEY = "hagane.blob.symbols";
const outlineOpen = ref(localStorage.getItem(OUTLINE_KEY) === "1");
watch(outlineOpen, (v) => localStorage.setItem(OUTLINE_KEY, v ? "1" : "0"));
const withOutline = computed(() => !!graphBranch.value && outlineOpen.value && !!showable.value && !preview.value);
// The file's bytes, from the UI API (a GET passes its cross-origin check).
const rawHref = computed(
  () => `/api/ui/repos/${encodeURIComponent(repoRef.value.owner)}/${encodeURIComponent(repoRef.value.repo)}/raw?${new URLSearchParams({ ref: gitRef.value, path: path.value })}`,
);
const showable = computed(() => blob.data && !blob.data.file.binary && !blob.data.file.lfs_pointer && blob.data.file.encoding === "utf-8");
const pointer = computed(() => (blob.data?.file.lfs_pointer ? parsePointer(blob.data.file.content) : null));
const editable = computed(() => mayEdit(repo.data, gitRef.value));
</script>

<template>
  <div class="container page stack">
    <div class="toolbar">
      <RefSelector :repo="repoRef" :current="gitRef" :default-branch="repo.data?.default_branch" :to="(r) => blobLink(repoRef, r, path)" />
      <Breadcrumb :repo="repoRef" :git-ref="gitRef" :path="path" />
    </div>
    <ErrorState v-if="blob.error" :error="blob.error" />
    <Loading v-else-if="!blob.data" />
    <template v-else>
      <div v-if="blob.data.last_commit" class="box">
        <CommitBar :repo="repoRef" :commit="blob.data.last_commit" :history="historyLink(repoRef, gitRef, path)" />
      </div>
      <div class="file-row" :class="{ split: withOutline }">
        <section class="box file" :aria-label="path">
          <header class="box-header">
            <span class="meta mono">
              <template v-if="showable">{{ plural(blob.data.lines, "line") }} · </template>{{ bytes(pointer?.size ?? blob.data.file.size) }}<template v-if="blob.data.language"> · {{ blob.data.language }}</template>
            </span>
            <span class="spacer" />
            <div v-if="renderable" class="btn-group" role="group" aria-label="View">
              <RouterLink :to="{ query: {} }" class="btn btn-small" :class="{ active: preview }" :aria-current="preview ? 'true' : undefined">Preview</RouterLink>
              <RouterLink :to="{ query: { display: 'source' } }" class="btn btn-small" :class="{ active: !preview }" :aria-current="!preview ? 'true' : undefined">Code</RouterLink>
            </div>
            <button
              v-if="graphBranch && showable && !preview"
              type="button"
              class="btn btn-small"
              :class="{ active: outlineOpen }"
              :aria-pressed="outlineOpen"
              title="This file's declarations, from the code graph"
              @click="outlineOpen = !outlineOpen"
            >
              <Icon name="list-unordered" />Symbols
            </button>
            <div class="btn-group">
              <RouterLink :to="blobLink(repoRef, blob.data.commit_id, path)" class="btn btn-small">Permalink</RouterLink>
              <RouterLink v-if="showable" :to="blameLink(repoRef, gitRef, path)" class="btn btn-small">Blame</RouterLink>
              <a :href="rawHref" class="btn btn-small" download><Icon name="download" />{{ blob.data.file.lfs_pointer ? "Pointer" : "Raw" }}</a>
            </div>
            <div v-if="editable" class="btn-group">
              <RouterLink v-if="!blob.data.file.lfs_pointer" :to="fileActionLink('edit-file', repoRef, gitRef, path)" class="btn btn-small"><Icon name="pencil" />Edit</RouterLink>
              <RouterLink :to="fileActionLink('delete-file', repoRef, gitRef, path)" class="btn btn-small icon-only" aria-label="Delete this file" title="Delete this file"><Icon name="trash" /></RouterLink>
            </div>
          </header>
          <LfsFile v-if="pointer" :repo="repoRef" :path="path" :pointer="pointer" />
          <p v-else-if="blob.data.file.lfs_pointer" class="box-empty">Stored with Git LFS.</p>
          <p v-else-if="blob.data.file.binary" class="box-empty">Binary file not shown. <a :href="rawHref" download>Download it</a>.</p>
          <p v-else-if="blob.data.file.encoding !== 'utf-8'" class="box-empty">This file isn't UTF-8 text, so it isn't shown.</p>
          <p v-else-if="lines.length === 0" class="box-empty">This file is empty.</p>
          <CsvTable v-else-if="preview && separator" :text="blob.data.file.content" :separator="separator" />
          <RenderedFile v-else-if="preview" :repo="repoRef" :git-ref="gitRef" :path="path" :text="blob.data.file.content" class="rendered" />
          <template v-else>
            <CodeView :lines="lines" :tokens="blob.data.highlight" />
            <p v-if="blob.data.file.truncated" class="box-empty small">
              This file is too large to show in full; only its start is shown. <a :href="rawHref" download>Download it</a>.
            </p>
          </template>
        </section>
        <FileOutline
          v-if="withOutline"
          :repo="repoRef"
          :git-ref="gitRef"
          :path="path"
          :graph-commit="graphBranch!.commit_id"
          :file-commit="blob.data.commit_id"
        >
          <template #close>
            <button type="button" class="btn btn-small icon-only" aria-label="Close symbols" @click="outlineOpen = false"><Icon name="x" /></button>
          </template>
        </FileOutline>
      </div>
    </template>
  </div>
</template>

<style scoped>
.file-row {
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: var(--space-3);
  align-items: start;
}

.file-row.split {
  grid-template-columns: minmax(0, 1fr) 280px;
}

@media (max-width: 900px) {
  .file-row.split {
    grid-template-columns: minmax(0, 1fr);
  }

  .file-row.split > :last-child {
    order: -1;
    position: static;
    max-height: 320px;
  }
}

.icon-only {
  padding: 0 6px;
}

.file {
  background: var(--color-surface-box-body);
}

.rendered {
  background: var(--color-surface-page);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.meta {
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-regular);
}
</style>
