<script setup lang="ts">
// A Markdown file or a Jupyter notebook, rendered by the server (getRenderedFile). Links stay on
// gitRef. Until it arrives, or if it can't be rendered, the text stands in.
import { api } from "@/api/client";
import type { RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import SafeHtml from "./SafeHtml.vue";

const props = defineProps<{ repo: RepoRef; gitRef: string; path: string; text: string }>();
const rendered = useLoad(
  () => [props.repo, props.gitRef, props.path],
  () => call(api.GET("/repos/{owner}/{repo}/rendered", { params: { path: props.repo, query: { ref: props.gitRef, path: props.path } } })),
);
</script>

<template>
  <SafeHtml v-if="rendered.data" :html="rendered.data.html" class="body" />
  <pre v-else class="body text" :aria-busy="rendered.loading">{{ text }}</pre>
</template>

<style scoped>
.body {
  padding: var(--space-4) var(--space-8);
}

.text {
  margin: 0;
  font-size: var(--font-size-ui-sm);
  line-height: 1.6;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}

:deep(.nb-cell) {
  margin-block: var(--space-3);
}

:deep(.nb-in) {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
}

:deep(.nb-in pre) {
  flex: 1;
  margin: 0;
}

:deep(.nb-prompt) {
  flex: none;
  width: 4ch;
  color: var(--color-text-muted);
  font-family: var(--font-mono);
  font-size: var(--font-size-ui-sm);
}

:deep(.nb-out) {
  margin-inline-start: calc(4ch + var(--space-2));
  margin-block-start: var(--space-2);
}

:deep(.nb-out pre) {
  margin: 0;
  background: none;
  white-space: pre-wrap;
}

:deep(.nb-stderr pre),
:deep(.nb-error pre) {
  color: var(--color-danger-text);
}

:deep(.nb-image img) {
  max-width: 100%;
  background: #fff;
}

@media (max-width: 767.98px) {
  .body {
    padding: var(--space-4);
  }
}
</style>
