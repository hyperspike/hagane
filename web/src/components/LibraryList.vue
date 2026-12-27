<script setup lang="ts">
// npm's packages (later PyPI's and Maven's), a repo's or an org's, the last changed first.
import type { Library } from "@/api/types";
import ErrorState from "./ErrorState.vue";
import Icon from "./Icon.vue";
import Loading from "./Loading.vue";
import LoadMore from "./LoadMore.vue";
import RelTime from "./RelTime.vue";
import { plural } from "@/lib/format";
import { libraryLink } from "@/lib/links";
import type { usePaged } from "@/lib/paged";

defineProps<{ libraries: ReturnType<typeof usePaged<Library>>; waiting?: boolean; empty: string }>();

/** Its name within the org, as the API's paths take it. */
const short = (l: Library) => l.name.replace(/^@[^/]+\//, "");
</script>

<template>
  <ErrorState v-if="libraries.error" :error="libraries.error" />
  <Loading v-else-if="waiting || libraries.loading" />
  <p v-else-if="!libraries.items.length" class="box box-empty">{{ empty }}</p>
  <ul v-else class="box list">
    <li v-for="l in libraries.items" :key="`${l.format}/${l.name}`" class="item">
      <Icon name="package" class="secondary" />
      <RouterLink :to="libraryLink({ owner: l.owner, repo: l.repo }, l.format, short(l))" class="strong name">{{ l.name }}</RouterLink>
      <span class="tag tag-outline small">{{ l.format }}</span>
      <span v-if="l.latest" class="tag tag-outline mono">{{ l.latest }}</span>
      <span class="muted small">{{ l.version_count ? plural(l.version_count, "version") : "No released versions" }}</span>
      <span v-if="l.description" class="secondary small desc">{{ l.description }}</span>
      <span class="spacer" />
      <span class="muted small">{{ l.repo }} · Changed <RelTime :at="l.updated_at" /></span>
    </li>
    <LoadMore v-if="libraries.next" :loading="libraries.loadingMore" @more="libraries.more" />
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

.name,
.desc {
  overflow-wrap: anywhere;
}

.spacer {
  flex: 1;
}
</style>
