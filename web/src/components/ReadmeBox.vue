<script setup lang="ts">
// The README under a file table. Markdown rendering needs the server-side
// sanitized HTML path (docs/research/ui-security.md §2.2), which the API
// doesn't offer yet, so the text is shown as it is.
import { computed } from "vue";
import type { FileContent } from "@/api/types";
import type { RepoRef } from "@/lib/links";
import { blobLink } from "@/lib/links";
import Icon from "./Icon.vue";

const props = defineProps<{ file: FileContent; repo: RepoRef; gitRef: string }>();
const name = computed(() => props.file.path.split("/").pop() ?? props.file.path);
</script>

<template>
  <section class="box readme" :aria-label="name">
    <header class="box-header">
      <Icon name="book" />
      <RouterLink :to="blobLink(repo, gitRef, file.path)" class="link-plain">{{ name }}</RouterLink>
    </header>
    <p v-if="file.binary || file.encoding !== 'utf-8'" class="box-empty">This README can't be shown as text.</p>
    <pre v-else class="text">{{ file.content }}</pre>
    <p v-if="file.truncated" class="box-empty small">Only the start of this README is shown.</p>
  </section>
</template>

<style scoped>
.readme {
  background: var(--color-surface-page);
}

.text {
  margin: 0;
  padding: var(--space-4) var(--space-6);
  font-size: var(--font-size-ui-sm);
  line-height: 1.6;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>
