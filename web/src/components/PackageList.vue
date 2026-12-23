<script setup lang="ts">
// Packages, a repo's or an org's, the last changed first.
import type { Package } from "@/api/types";
import ErrorState from "./ErrorState.vue";
import Icon from "./Icon.vue";
import Loading from "./Loading.vue";
import LoadMore from "./LoadMore.vue";
import RelTime from "./RelTime.vue";
import { plural } from "@/lib/format";
import { packageLink } from "@/lib/links";
import type { usePaged } from "@/lib/paged";

defineProps<{ packages: ReturnType<typeof usePaged<Package>>; waiting?: boolean; empty: string }>();
</script>

<template>
  <ErrorState v-if="packages.error" :error="packages.error" />
  <Loading v-else-if="waiting || packages.loading" />
  <p v-else-if="!packages.items.length" class="box box-empty">{{ empty }}</p>
  <ul v-else class="box list">
    <li v-for="p in packages.items" :key="`${p.owner}/${p.repo}/${p.image}`" class="item">
      <Icon name="package" class="secondary" />
      <RouterLink :to="packageLink({ owner: p.owner, repo: p.repo }, p.image)" class="strong name">{{ [p.owner, p.repo, p.image].filter(Boolean).join("/") }}</RouterLink>
      <span v-if="p.latest_tag" class="tag tag-outline mono">{{ p.latest_tag }}</span>
      <span class="muted small">{{ p.tag_count ? plural(p.tag_count, "tag") : "No tags" }}</span>
      <span class="spacer" />
      <span class="muted small">Changed <RelTime :at="p.updated_at" /></span>
    </li>
    <LoadMore v-if="packages.next" :loading="packages.loadingMore" @more="packages.more" />
  </ul>
</template>

<style scoped>
.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-3) var(--space-4);
}

.item + .item {
  border-top: var(--border-width) solid var(--color-border-default);
}

.name {
  overflow-wrap: anywhere;
}

.spacer {
  flex: 1;
}
</style>
