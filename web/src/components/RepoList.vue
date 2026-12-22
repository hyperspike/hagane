<script setup lang="ts">
// A page of repositories, as an org's page and a user's profile list them.
import type { Repository } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { repoLink } from "@/lib/links";
import type { Paged } from "@/lib/paged";

// full: by owner/name, for repositories of many owners, such as forks.
defineProps<{ repos: Paged<Repository>; empty: string; waiting?: boolean; full?: boolean }>();
const label = { private: "Private", internal: "Internal", limited: "Limited", public: "" } as const;
</script>

<template>
  <ErrorState v-if="repos.error" :error="repos.error" />
  <Loading v-else-if="repos.loading || waiting" />
  <p v-else-if="repos.items.length === 0" class="box box-empty">{{ empty }}</p>
  <ul v-else class="box list">
    <li v-for="r in repos.items" :key="r.id" class="item">
      <div class="row">
        <Icon :name="r.visibility === 'private' ? 'lock' : 'repo'" class="secondary" />
        <RouterLink :to="repoLink({ owner: r.owner.login, repo: r.name })" class="repo-name">{{ full ? `${r.owner.login}/${r.name}` : r.name }}</RouterLink>
        <span v-if="label[r.visibility]" class="tag tag-outline">{{ label[r.visibility] }}</span>
        <span v-if="r.archived" class="tag tag-outline">Archived</span>
        <span v-if="r.fork_of && !full" class="tag tag-outline"><Icon name="repo-forked" :size="12" />Fork</span>
      </div>
      <p v-if="r.description" class="secondary">{{ r.description }}</p>
      <div v-if="r.topics?.length" class="row">
        <span v-for="t in r.topics" :key="t" class="tag">{{ t }}</span>
      </div>
      <p class="muted small">Updated <RelTime :at="r.updated_at" /></p>
    </li>
    <LoadMore v-if="repos.next" :loading="repos.loadingMore" @more="repos.more" />
  </ul>
</template>

<style scoped>
.list {
  list-style: none;
  margin: 0;
  padding: 0;
  background: var(--color-surface-page);
}

.item {
  display: flex;
  flex-direction: column;
  gap: 6px;
  padding: var(--space-3) var(--space-4);
  border-top: var(--border-width) solid var(--color-border-default);
}

.item:first-child {
  border-top: 0;
}

.repo-name {
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
}
</style>
