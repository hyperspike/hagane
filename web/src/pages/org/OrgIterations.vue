<script setup lang="ts">
// Org settings › Iterations (D10): the org's cadences. A project's
// iteration field may follow one and then has its iterations; each
// iteration here sums the time on the issues in it, across projects.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { formatMinutes } from "@/lib/duration";
import { call, useLoad } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

type Cadence = components["schemas"]["Cadence"];
const { login, can } = useOrg();
const bump = ref(0);
const cadences = useLoad(
  () => [login.value, bump.value],
  () => call(api.GET("/orgs/{org}/cadences", { params: { path: { org: login.value } } })),
);
const canWrite = computed(() => can("org.iterations.write"));
const today = new Date().toISOString().slice(0, 10);
const form = reactive({ id: "", title: "", start_date: today, weeks: 2, ahead: 3, open: false });
function start(c?: Cadence) {
  Object.assign(form, c ? { ...c, open: true } : { id: "", title: "Sprint", start_date: today, weeks: 2, ahead: 3, open: true });
}
const busy = ref(false);
const error = ref("");
const confirming = ref("");
const shown = ref<Cadence | null>(null);
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const save = () =>
  act(async () => {
    const body = { title: form.title.trim(), start_date: form.start_date, weeks: Number(form.weeks), ahead: Number(form.ahead) };
    const org = login.value;
    if (form.id) await callSettled(api.PATCH("/orgs/{org}/cadences/{id}", { params: { path: { org, id: form.id } }, body }));
    else await callSettled(api.POST("/orgs/{org}/cadences", { params: { path: { org } }, body }));
    form.open = false;
    bump.value++;
  });
const remove = (c: Cadence) =>
  act(async () => {
    await done(api.DELETE("/orgs/{org}/cadences/{id}", { params: { path: { org: login.value, id: c.id } } }));
    confirming.value = "";
    if (shown.value?.id === c.id) shown.value = null;
    bump.value++;
  });
const show = (c: Cadence) =>
  act(async () => {
    shown.value = shown.value?.id === c.id ? null : await call(api.GET("/orgs/{org}/cadences/{id}", { params: { path: { org: login.value, id: c.id } } }));
  });
</script>

<template>
  <section class="box" aria-labelledby="oi-h">
    <header class="box-header">
      <h2 id="oi-h" class="h">Iterations</h2>
      <span class="spacer" />
      <button v-if="canWrite && !form.open" type="button" class="btn btn-small btn-primary" @click="start()"><Icon name="plus" />New cadence</button>
    </header>
    <p class="box-row small secondary">
      A cadence makes numbered iterations of a fixed length, a few ahead. An iteration field of any of the organization's projects can follow one,
      so every project shares the same iterations, and the time on their issues adds up here.
    </p>
    <form v-if="form.open" class="box-row editor" @submit.prevent="save">
      <label class="field">Title <input v-model="form.title" class="input" required maxlength="100" /></label>
      <label class="field">Starts <input v-model="form.start_date" class="input" type="date" required /></label>
      <label class="field">Weeks each <input v-model="form.weeks" class="input input-small" type="number" min="1" max="8" required /></label>
      <label class="field">Made ahead <input v-model="form.ahead" class="input input-small" type="number" min="1" max="12" required /></label>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !form.title.trim()">{{ form.id ? "Save" : "Create cadence" }}</button>
        <button type="button" class="btn btn-small" @click="form.open = false">Cancel</button>
      </div>
    </form>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
    <ErrorState v-if="cadences.error" :error="cadences.error" />
    <Loading v-else-if="!cadences.data" />
    <p v-else-if="!cadences.data.items.length" class="box-empty">No cadences yet.</p>
    <ul v-else class="list">
      <li v-for="c in cadences.data.items" :key="c.id" class="item">
        <div class="box-row">
          <button type="button" class="link-button name" :aria-expanded="shown?.id === c.id" @click="show(c)">{{ c.title }}</button>
          <span class="desc secondary small">
            Every {{ c.weeks }} week{{ c.weeks === 1 ? "" : "s" }} from {{ c.start_date }}<template v-if="c.current"> · now {{ c.title }} {{ c.current }}</template>
          </span>
          <template v-if="canWrite">
            <button type="button" class="btn btn-small" @click="start(c)">Edit</button>
            <button v-if="confirming !== c.id" type="button" class="btn btn-small" @click="confirming = c.id">Delete</button>
            <button v-else type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(c)">Delete {{ c.title }}? Fields keep their iterations</button>
          </template>
        </div>
        <table v-if="shown?.id === c.id && shown.iterations" class="its small">
          <thead><tr><th scope="col">Iteration</th><th scope="col">Dates</th><th scope="col">Issues</th><th scope="col">Estimated</th><th scope="col">Spent</th></tr></thead>
          <tbody>
            <tr v-for="it in shown.iterations" :key="it.id" :class="{ current: it.number === c.current }">
              <td>{{ it.title }}<span v-if="it.number === c.current" class="tag tag-outline">Current</span></td>
              <td class="secondary">{{ it.start_date }} – {{ it.end_date }}</td>
              <td>{{ it.issues }}</td>
              <td>{{ it.estimate_minutes ? formatMinutes(it.estimate_minutes) : "—" }}</td>
              <td>{{ it.spent_minutes ? formatMinutes(it.spent_minutes) : "—" }}</td>
            </tr>
          </tbody>
        </table>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
  font-weight: var(--font-weight-medium);
}

.spacer,
.desc {
  flex: 1;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.editor {
  flex-wrap: wrap;
  gap: var(--space-2);
}

.its {
  width: 100%;
  border-collapse: collapse;
}

.its th,
.its td {
  padding: var(--space-1) var(--space-3);
  text-align: left;
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.its tr.current td {
  font-weight: var(--font-weight-medium);
}
</style>
