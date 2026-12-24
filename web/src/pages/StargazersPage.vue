<script setup lang="ts">
// Who has starred a repository, newest first.
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const stars = usePaged(
  () => `${repoRef.value.owner}/${repoRef.value.repo}`,
  (cursor) => call(api.GET("/repos/{owner}/{repo}/stargazers", { params: { path: repoRef.value, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
</script>

<template>
  <div class="container page stack">
    <h2 class="h">Stargazers</h2>
    <ErrorState v-if="stars.error" :error="stars.error" />
    <Loading v-else-if="stars.loading" />
    <p v-else-if="stars.items.length === 0" class="box box-empty">Nobody has starred {{ repoRef.owner }}/{{ repoRef.repo }} yet.</p>
    <ul v-else class="box list">
      <li v-for="s in stars.items" :key="s.user.login + s.starred_at" class="item">
        <RouterLink v-if="s.user.login !== 'ghost'" :to="`/${s.user.login}`" class="strong">{{ s.user.login }}</RouterLink>
        <span v-else class="strong">ghost</span>
        <span v-if="s.user.display_name" class="secondary">{{ s.user.display_name }}</span>
        <span class="muted small">starred <RelTime :at="s.starred_at" /></span>
      </li>
      <LoadMore v-if="stars.next" :loading="stars.loadingMore" @more="stars.more" />
    </ul>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h);
}

.item {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
}
</style>
