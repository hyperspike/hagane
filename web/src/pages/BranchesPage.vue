<script setup lang="ts">
// Every branch, the default first, each with its tip and a compare link.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { shortSha } from "@/lib/format";
import { commitLink, compareLink, treeLink } from "@/lib/links";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const branches = usePaged(repoRef, (cursor) =>
  call(api.GET("/repos/{owner}/{repo}/branches", { params: { path: repoRef.value, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const def = computed(() => repo.data!.default_branch);
const sorted = computed(() => [...branches.items].sort((a, b) => Number(b.name === def.value) - Number(a.name === def.value)));
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="branches.error" :error="branches.error" />
    <Loading v-else-if="branches.loading" />
    <section v-else class="box" aria-labelledby="branches-h">
      <header class="box-header"><h2 id="branches-h" class="h">Branches</h2></header>
      <ul class="list">
        <li v-for="b in sorted" :key="b.name" class="box-row">
          <Icon name="git-branch" class="secondary" />
          <RouterLink :to="treeLink(repoRef, b.name)" class="name ellipsis">{{ b.name }}</RouterLink>
          <span v-if="b.name === def" class="tag">Default</span>
          <Icon v-if="b.protected" name="shield-lock" label="Protected" class="secondary" />
          <span class="spacer" />
          <RouterLink :to="commitLink(repoRef, b.commit)" class="sha">{{ shortSha(b.commit) }}</RouterLink>
          <RouterLink v-if="b.name !== def" :to="compareLink(repoRef, def, b.name)" class="btn btn-small"><Icon name="git-compare" />Compare</RouterLink>
        </li>
      </ul>
      <LoadMore v-if="branches.next" :loading="branches.loadingMore" @more="branches.more" />
    </section>
  </div>
</template>

<style scoped>
.h {
  font-size: var(--font-size-base);
  font-weight: var(--font-weight-medium);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
  background: var(--color-surface-page);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.name {
  font-weight: var(--font-weight-medium);
}
</style>
