<script setup lang="ts">
// A Markdown file, rendered by the server (getRenderedFile). Links stay on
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

@media (max-width: 767.98px) {
  .body {
    padding: var(--space-4);
  }
}
</style>
