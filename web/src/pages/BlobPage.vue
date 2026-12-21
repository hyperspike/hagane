<script setup lang="ts">
// One file at a ref: the latest commit to change it, then its lines.
import { computed } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import Breadcrumb from "@/components/Breadcrumb.vue";
import CodeView from "@/components/CodeView.vue";
import CommitBar from "@/components/CommitBar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RefSelector from "@/components/RefSelector.vue";
import { bytes, plural } from "@/lib/format";
import { blameLink, blobLink, historyLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";
import { linesOf } from "@/lib/text";
import { isMarkdown } from "@/lib/markdown";
import RenderedFile from "@/components/RenderedFile.vue";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const gitRef = computed(() => param(route.params.ref));
const path = computed(() => param(route.params.path));

const blob = useLoad(
  () => [repoRef.value, gitRef.value, path.value],
  () => call(api.GET("/repos/{owner}/{repo}/blob", { params: { path: repoRef.value, query: { ref: gitRef.value, path: path.value, highlight: true } } })),
);
const lines = computed(() => (blob.data && !blob.data.file.binary && blob.data.file.encoding === "utf-8" ? linesOf(blob.data.file.content) : []));
// Markdown shows rendered unless ?display=source asks for the text.
const renderable = computed(() => !!showable.value && isMarkdown(path.value) && !blob.data!.file.truncated);
const preview = computed(() => renderable.value && route.query.display !== "source");
const showable = computed(() => blob.data && !blob.data.file.binary && !blob.data.file.lfs_pointer && blob.data.file.encoding === "utf-8");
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
      <section class="box file" :aria-label="path">
        <header class="box-header">
          <span class="meta mono">
            <template v-if="showable">{{ plural(blob.data.lines, "line") }} · </template>{{ bytes(blob.data.file.size) }}<template v-if="blob.data.language"> · {{ blob.data.language }}</template>
          </span>
          <span class="spacer" />
          <div v-if="renderable" class="btn-group" role="group" aria-label="View">
            <RouterLink :to="{ query: {} }" class="btn btn-small" :class="{ active: preview }" :aria-current="preview ? 'true' : undefined">Preview</RouterLink>
            <RouterLink :to="{ query: { display: 'source' } }" class="btn btn-small" :class="{ active: !preview }" :aria-current="!preview ? 'true' : undefined">Code</RouterLink>
          </div>
          <div class="btn-group">
            <RouterLink :to="blobLink(repoRef, blob.data.commit_id, path)" class="btn btn-small">Permalink</RouterLink>
            <RouterLink v-if="showable" :to="blameLink(repoRef, gitRef, path)" class="btn btn-small">Blame</RouterLink>
          </div>
        </header>
        <p v-if="blob.data.file.lfs_pointer" class="box-empty">Stored with Git LFS.</p>
        <p v-else-if="blob.data.file.binary" class="box-empty">Binary file not shown.</p>
        <p v-else-if="blob.data.file.encoding !== 'utf-8'" class="box-empty">This file isn't UTF-8 text, so it isn't shown.</p>
        <p v-else-if="lines.length === 0" class="box-empty">This file is empty.</p>
        <RenderedFile v-else-if="preview" :repo="repoRef" :git-ref="gitRef" :path="path" :text="blob.data.file.content" class="rendered" />
        <template v-else>
          <CodeView :lines="lines" :tokens="blob.data.highlight" />
          <p v-if="blob.data.file.truncated" class="box-empty small">This file is too large to show in full; only its start is shown.</p>
        </template>
      </section>
    </template>
  </div>
</template>

<style scoped>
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
