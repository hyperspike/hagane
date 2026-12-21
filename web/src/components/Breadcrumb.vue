<script setup lang="ts">
// repo / dir / dir / file, each directory a link to its tree.
import { computed } from "vue";
import type { RepoRef } from "@/lib/links";
import { treeLink } from "@/lib/links";
import Icon from "./Icon.vue";

const props = defineProps<{ repo: RepoRef; gitRef: string; path: string }>();

const parts = computed(() => {
  const segs = props.path ? props.path.split("/") : [];
  return segs.map((name, i) => ({ name, path: segs.slice(0, i + 1).join("/"), last: i === segs.length - 1 }));
});

async function copy() {
  try {
    await navigator.clipboard.writeText(props.path);
  } catch {
    // Clipboard access can be refused; nothing to do.
  }
}
</script>

<template>
  <nav class="breadcrumb" aria-label="Path">
    <RouterLink :to="treeLink(repo, gitRef)" class="seg">{{ repo.repo }}</RouterLink>
    <template v-for="p in parts" :key="p.path">
      <span class="sep" aria-hidden="true">/</span>
      <span v-if="p.last" class="seg last" aria-current="page">{{ p.name }}</span>
      <RouterLink v-else :to="treeLink(repo, gitRef, p.path)" class="seg">{{ p.name }}</RouterLink>
    </template>
    <button v-if="path" type="button" class="copy" title="Copy path" aria-label="Copy path" @click="copy">
      <Icon name="copy" />
    </button>
  </nav>
</template>

<style scoped>
.breadcrumb {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: 2px;
  font-size: var(--font-size-base);
  min-width: 0;
}

.seg {
  overflow-wrap: anywhere;
}

.last {
  color: var(--color-text-default);
}

.sep {
  color: var(--color-text-muted);
  padding: 0 2px;
}

.copy {
  margin-left: 6px;
  padding: 2px;
  border: 0;
  background: none;
  color: var(--color-text-secondary);
  cursor: pointer;
}
</style>
