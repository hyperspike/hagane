<script setup lang="ts">
// Settings › Environments: where the repo's workflows deploy. A job naming
// one (environment: production) is a deployment to it; when it has
// reviewers, the job waits for one of them. A workflow naming a new one
// makes it, unprotected.
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const router = useRouter();
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo }));
const canWrite = computed(() => !!repo.data?.viewer_permissions?.includes("repo.environments.write"));
const envs = useLoad(
  () => `${path.value.owner}/${path.value.repo}#envs`,
  () => call(api.GET("/repos/{owner}/{repo}/environments", { params: { path: path.value } })),
);
const adding = ref(false);
const name = ref("");
const busy = ref(false);
const error = ref("");
async function add() {
  const n = name.value.trim();
  if (!n || /[,\\]/.test(n) || n.startsWith("/")) return void (error.value = "A name has no comma or backslash, and doesn't start with /.");
  busy.value = true;
  error.value = "";
  try {
    await call(api.PUT("/repos/{owner}/{repo}/environments/{environment}", { params: { path: { ...path.value, environment: n } }, body: {} }));
    await router.push({ name: "settings-environment", params: { ...path.value, environment: n } });
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const rules = (e: { reviewers: unknown[]; ref_patterns: string[]; prevent_self_review: boolean; wait_timer: number; protection_rules: unknown[] }) =>
  [
    e.reviewers.length ? `${e.reviewers.length} reviewer${e.reviewers.length === 1 ? "" : "s"}` : "",
    e.wait_timer ? `waits ${e.wait_timer} min` : "",
    e.protection_rules.length ? `${e.protection_rules.length} protection rule${e.protection_rules.length === 1 ? "" : "s"}` : "",
    e.ref_patterns.length ? `from ${e.ref_patterns.join(", ")}` : "",
    e.prevent_self_review ? "no self-review" : "",
  ].filter(Boolean).join(" · ") || "Unprotected: deployments go ahead";
</script>

<template>
  <div class="stack">
    <div class="bar">
      <div>
        <h2 class="h">Environments</h2>
        <p class="secondary small intro">
          A job with <span class="mono">environment: NAME</span> deploys there, and outside tools record their deployments through the API. With reviewers, a wait timer
          or protection rules, a deployment waits until they all pass; a job gets the environment's secrets and variables, and its OIDC tokens name the environment, only
          once approved.
        </p>
      </div>
      <button v-if="canWrite && !adding" type="button" class="btn btn-small" @click="adding = true"><Icon name="plus" />New environment</button>
    </div>

    <form v-if="adding" class="box" aria-label="New environment" @submit.prevent="add">
      <fieldset class="pad plain stack-sm" :disabled="busy">
        <div class="field">
          <label for="env-name">Name</label>
          <input id="env-name" v-model="name" class="input" required maxlength="255" autocomplete="off" spellcheck="false" placeholder="production" />
        </div>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">Add environment</button>
          <button type="button" class="btn" @click="adding = false">Cancel</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>

    <section class="box" aria-label="Environments">
      <ErrorState v-if="envs.error" :error="envs.error" />
      <Loading v-else-if="!envs.data" />
      <p v-else-if="!envs.data.items.length" class="box-empty">No environments yet. A workflow naming one makes it.</p>
      <ul v-else class="list">
        <li v-for="e in envs.data.items" :key="e.name" class="row">
          <Icon :name="e.protected ? 'shield-lock' : 'rocket'" />
          <RouterLink class="strong" :to="{ name: 'settings-environment', params: { ...path, environment: e.name } }">{{ e.name }}</RouterLink>
          <span class="small secondary grow ellipsis">{{ rules(e) }}</span>
          <span class="small secondary">Updated <RelTime :at="e.updated_at" /></span>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
  max-width: 60ch;
}

.bar {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.pad {
  padding: var(--space-3) var(--space-4);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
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
  padding: var(--space-2) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
