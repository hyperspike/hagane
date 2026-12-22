<script setup lang="ts">
// Who is trusted to run workflows from their forks without approval
// ("Approve, and always trust"), and taking that back.
import { ref } from "vue";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { actionsLink, ownerLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const round = ref(0);
const list = useLoad(
  () => `${repoRef.value.owner}/${repoRef.value.repo}#${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/actions/trusted", { params: { path: repoRef.value } })),
);
const can = () => !!repo.data?.viewer_permissions?.includes("repo.actions.approve");
const error = ref("");
async function untrust(login: string) {
  if (!confirm(`Stop trusting ${login}? Their next fork pull request's runs will wait for approval.`)) return;
  error.value = "";
  try {
    await done(api.DELETE("/repos/{owner}/{repo}/actions/trusted/{login}", { params: { path: { ...repoRef.value, login } } }));
    round.value++;
  } catch (e) {
    error.value = failure(e);
  }
}
</script>

<template>
  <div class="container page narrow stack">
    <p class="back"><RouterLink :to="actionsLink(repoRef)" class="small"><Icon name="arrow-left" :size="12" /> Workflow runs</RouterLink></p>
    <div>
      <h2 class="h">Trusted contributors</h2>
      <p class="secondary small intro">
        Workflow runs for their fork pull requests start without waiting for approval. They still get no secrets and a read-only token. People who can write here
        are always trusted.
      </p>
    </div>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <div class="box">
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="!list.data" />
      <p v-else-if="!list.data.items.length" class="box-empty">Nobody yet. “Approve, and always trust” on a waiting run adds its author.</p>
      <ul v-else class="list">
        <li v-for="t in list.data.items" :key="t.user.login" class="row">
          <Avatar :name="t.user.login" :src="t.user.avatar_url" :size="24" />
          <div class="grow">
            <RouterLink :to="ownerLink(t.user.login)" class="strong">{{ t.user.login }}</RouterLink>
            <p class="small secondary">Trusted <RelTime :at="t.created_at" /><template v-if="t.granted_by"> by {{ t.granted_by.login }}</template></p>
          </div>
          <button v-if="can()" type="button" class="btn btn-small btn-danger" :aria-label="`Stop trusting ${t.user.login}`" @click="untrust(t.user.login)">Stop trusting</button>
        </li>
      </ul>
    </div>
  </div>
</template>

<style scoped>
.narrow {
  max-width: 880px;
}

.back {
  margin: 0;
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
