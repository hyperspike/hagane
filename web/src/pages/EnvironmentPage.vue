<script setup lang="ts">
// Settings › Environments › one: who approves its deployments and from
// which refs, its secrets and variables, and its recent deployments.
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import ValuesPanel from "@/components/actions/ValuesPanel.vue";
import { environmentValues } from "@/lib/actionsValues";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

type Reviewer = components["schemas"]["EnvironmentReviewer"];
const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const env = computed(() => String(route.params.environment));
const path = computed(() => ({ owner: repoRef.value.owner, repo: repoRef.value.repo, environment: env.value }));
const can = (p: string) => !!repo.data?.viewer_permissions?.includes(p);
const round = ref(0);
const e = useLoad(
  () => `${path.value.owner}/${path.value.repo}/${env.value}#${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/environments/{environment}", { params: { path: path.value } })),
);
const deployments = useLoad(
  () => `${path.value.owner}/${path.value.repo}/${env.value}#d${round.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/deployments", { params: { path: { owner: path.value.owner, repo: path.value.repo }, query: { environment: env.value, limit: 10 } } })),
);
const scope = computed(() => environmentValues(path.value.owner, path.value.repo, env.value));

// The protection form, filled from what's stored.
const reviewers = ref<Reviewer[]>([]);
const patterns = ref("");
const preventSelf = ref(false);
watch(
  () => e.data,
  (d) => {
    if (!d) return;
    reviewers.value = d.reviewers.map((r) => ({ ...r }));
    patterns.value = d.ref_patterns.join("\n");
    preventSelf.value = d.prevent_self_review;
  },
  { immediate: true },
);
const newKind = ref<Reviewer["kind"]>("user");
const newName = ref("");
function addReviewer() {
  const n = newName.value.trim();
  if (!n || reviewers.value.some((r) => r.kind === newKind.value && r.name.toLowerCase() === n.toLowerCase())) return;
  reviewers.value.push({ kind: newKind.value, name: n });
  newName.value = "";
}
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    const ref_patterns = patterns.value.split("\n").map((p) => p.trim()).filter(Boolean);
    await call(api.PUT("/repos/{owner}/{repo}/environments/{environment}", { params: { path: path.value }, body: { reviewers: reviewers.value, ref_patterns, prevent_self_review: preventSelf.value } }));
    saved.value = true;
    round.value++;
  } catch (err) {
    error.value = failure(err);
  } finally {
    busy.value = false;
  }
}
async function remove() {
  if (!confirm(`Remove the environment ${env.value}, with its secrets and variables? Deployments waiting for a review are rejected.`)) return;
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/repos/{owner}/{repo}/environments/{environment}", { params: { path: path.value } }));
    await router.push({ name: "settings-environments", params: { owner: path.value.owner, repo: path.value.repo } });
  } catch (err) {
    error.value = failure(err);
  } finally {
    busy.value = false;
  }
}
const stateIcon = (s: string) => (s === "success" ? "check-circle-fill" : s === "failure" || s === "rejected" ? "x-circle-fill" : s === "waiting" ? "clock" : s === "cancelled" ? "circle-slash" : "dot-fill");
</script>

<template>
  <div class="stack">
    <RouterLink class="small" :to="{ name: 'settings-environments', params: { owner: path.owner, repo: path.repo } }"><Icon name="arrow-left" />Environments</RouterLink>
    <ErrorState v-if="e.error" :error="e.error" />
    <Loading v-else-if="!e.data" />
    <template v-else>
      <h2 class="h"><Icon :name="e.data.protected ? 'shield-lock' : 'rocket'" /> {{ e.data.name }}</h2>

      <form class="box" aria-labelledby="env-p-h" @submit.prevent="save">
        <h3 id="env-p-h" class="box-header hh"><Icon name="shield-lock" /> Protection</h3>
        <fieldset class="pad plain stack-sm" :disabled="busy || !can('repo.environments.write')">
          <div class="field">
            <span class="label">Required reviewers</span>
            <p class="help small secondary">One of them approves each deployment before its job runs. None, and deployments go ahead. A reviewer is a person, or a team of the organization; agents can't review.</p>
            <ul v-if="reviewers.length" class="list chips">
              <li v-for="(r, i) in reviewers" :key="r.kind + r.name" class="chip">
                <Icon :name="r.kind === 'team' ? 'people' : 'person'" />{{ r.name }}
                <button type="button" class="btn btn-small" :aria-label="`Remove ${r.name}`" @click="reviewers.splice(i, 1)"><Icon name="x" /></button>
              </li>
            </ul>
            <div class="field-row">
              <select v-model="newKind" class="input narrow" aria-label="Reviewer kind">
                <option value="user">Person</option>
                <option value="team">Team</option>
              </select>
              <input v-model="newName" class="input" :placeholder="newKind === 'team' ? 'team-slug' : 'login'" aria-label="Reviewer" autocomplete="off" spellcheck="false" @keydown.enter.prevent="addReviewer" />
              <button type="button" class="btn" :disabled="reviewers.length >= 20" @click="addReviewer"><Icon name="plus" />Add</button>
            </div>
          </div>
          <label class="check">
            <input v-model="preventSelf" type="checkbox" />
            Prevent self-review: whoever started a run (or the person an agent's run acts for) can't approve its deployments
          </label>
          <div class="field">
            <label for="env-refs">Deployment refs</label>
            <textarea id="env-refs" v-model="patterns" class="input mono" rows="3" spellcheck="false" placeholder="main&#10;release/*&#10;refs/tags/v*" />
            <p class="help small secondary">One pattern a line: a branch name or a full ref, with * and **; <span class="mono">~DEFAULT_BRANCH</span> is the default branch. A job from any other ref fails. None: any ref.</p>
          </div>
          <div v-if="can('repo.environments.write')" class="field-row">
            <button type="submit" class="btn btn-primary">Save protection</button>
            <span v-if="saved" class="small secondary" role="status"><Icon name="check" />Saved</span>
            <span class="grow" />
            <button type="button" class="btn btn-danger" @click="remove"><Icon name="trash" />Remove environment</button>
          </div>
          <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
        </fieldset>
      </form>

      <ValuesPanel v-if="can('repo.secrets.write')" :scope="scope" :scope-key="`${path.owner}/${path.repo}/env/${path.environment}`" />

      <section class="box" aria-labelledby="env-d-h">
        <h3 id="env-d-h" class="box-header hh"><Icon name="rocket" /> Recent deployments</h3>
        <ErrorState v-if="deployments.error" :error="deployments.error" />
        <Loading v-else-if="!deployments.data" />
        <p v-else-if="!deployments.data.items.length" class="box-empty">No deployments yet.</p>
        <ul v-else class="list">
          <li v-for="d in deployments.data.items" :key="d.id" class="row">
            <Icon :name="stateIcon(d.state)" :label="d.state" />
            <RouterLink :to="{ name: 'run', params: { owner: path.owner, repo: path.repo, number: d.run_number } }">#{{ d.run_number }} {{ d.job_name }}</RouterLink>
            <span class="mono small secondary grow ellipsis">{{ d.ref.replace(/^refs\/heads\//, "") }} · {{ d.sha.slice(0, 10) }}</span>
            <span class="small secondary">{{ d.state }}<template v-if="d.reviews.length"> by {{ d.reviews.at(-1)?.reviewer }}</template></span>
            <span class="small secondary"><RelTime :at="d.updated_at" /></span>
          </li>
        </ul>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.hh {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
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

.label {
  font-weight: 600;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
  margin: var(--space-2) 0;
}

.chip {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  padding: var(--space-1) var(--space-2);
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-pill);
}

.narrow {
  width: auto;
  flex: none;
}

.check {
  display: flex;
  align-items: center;
  gap: var(--space-2);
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
