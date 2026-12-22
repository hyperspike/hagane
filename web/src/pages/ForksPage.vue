<script setup lang="ts">
// A repository's forks that the viewer can see, by owner and name, each
// marked with its visibility; the Fork button makes another.
import { api } from "@/api/client";
import RepoList from "@/components/RepoList.vue";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const forks = usePaged(
  () => `${repoRef.value.owner}/${repoRef.value.repo}`,
  (cursor) => call(api.GET("/repos/{owner}/{repo}/forks", { params: { path: repoRef.value, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
</script>

<template>
  <div class="container page stack">
    <h2 class="h">Forks</h2>
    <RepoList :repos="forks" full :empty="`${repoRef.owner}/${repoRef.repo} has no forks you can see.`" />
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h);
}
</style>
