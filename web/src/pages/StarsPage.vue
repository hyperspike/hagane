<script setup lang="ts">
// The repositories you've starred that you can still see, newest star first.
import { api } from "@/api/client";
import RepoList from "@/components/RepoList.vue";
import { call } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { session } from "@/lib/session";

const stars = usePaged(
  () => session.user?.login,
  (cursor) => call(api.GET("/user/starred", { params: { query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
</script>

<template>
  <div class="container page stack">
    <h1 class="h">Your stars</h1>
    <RepoList :repos="stars" full :waiting="session.user === undefined" empty="You haven't starred a repository you can see. Star one from its page." />
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h2);
}
</style>
