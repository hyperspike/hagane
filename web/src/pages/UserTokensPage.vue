<script setup lang="ts">
// Your personal API tokens: bearer tokens that act as you, for scripts and
// other tools.
import { api } from "@/api/client";
import type { CreateWorkloadToken } from "@/api/types";
import WorkloadTokens from "@/components/WorkloadTokens.vue";
import { call } from "@/lib/load";
import { done } from "@/lib/mutate";
import { session } from "@/lib/session";

const list = () => call(api.GET("/user/tokens"));
const mint = (b: CreateWorkloadToken) =>
  call(api.POST("/user/tokens", { body: { ...b, name: b.name ?? "" } }));
const revoke = (id: string) => done(api.DELETE("/user/tokens/{token_id}", { params: { path: { token_id: id } } }));
</script>

<template>
  <div class="container page narrow stack">
    <h1 class="h1">API tokens</h1>
    <p class="secondary intro">
      A token lets a script or another tool use Hagane's API as you. Give it only the scopes and repositories it needs. It also works as
      git's password over HTTPS; for a one-off, a <RouterLink :to="{ name: 'user-git' }">git token</RouterLink> lasts only hours.
    </p>
    <WorkloadTokens kind="user" :scope-key="session.user?.login ?? ''" :list="list" :mint="mint" :revoke="revoke" />
  </div>
</template>

<style scoped>
.narrow {
  max-width: 760px;
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.intro {
  margin: 0;
}
</style>
