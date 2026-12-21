<script setup lang="ts">
// A repo's milestones, open or closed, each with its progress; with
// repo.issues.triage, new ones, edits, closing and deleting.
import { computed, reactive, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { Milestone } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { issuesLink, milestonesLink } from "@/lib/links";
import { call } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const state = computed(() => (route.query.state === "closed" ? ("closed" as const) : ("open" as const)));
const list = usePaged(
  () => JSON.stringify([repoRef.value, state.value]),
  (cursor) =>
    call(api.GET("/repos/{owner}/{repo}/milestones", { params: { path: repoRef.value, query: { state: state.value, limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.issues.triage"));
const pct = (m: Milestone) => {
  const all = m.open_issues + m.closed_issues;
  return all ? Math.round((100 * m.closed_issues) / all) : 0;
};
const overdue = (m: Milestone) => m.state === "open" && !!m.due_on && m.due_on < new Date().toISOString().slice(0, 10);

const form = reactive({ id: "", title: "", description: "", due_on: "", open: false });
function start(m?: Milestone) {
  Object.assign(form, m ? { id: m.id, title: m.title, description: m.description, due_on: m.due_on ?? "" } : { id: "", title: "", description: "", due_on: "" });
  form.open = true;
}
const busy = ref(false);
const error = ref("");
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
const mpath = (id: string) => ({ ...repoRef.value, milestone_id: id });
const save = () =>
  act(async () => {
    if (form.id) {
      const was = list.items.find((x) => x.id === form.id);
      const body = { title: form.title.trim(), description: form.description, ...(form.due_on ? { due_on: form.due_on } : was?.due_on ? { clear_due_on: true } : {}) };
      const m = await callSettled(api.PATCH("/repos/{owner}/{repo}/milestones/{milestone_id}", { params: { path: mpath(form.id) }, body }));
      list.items.splice(list.items.findIndex((x) => x.id === m.id), 1, m);
    } else {
      const body = { title: form.title.trim(), description: form.description, ...(form.due_on ? { due_on: form.due_on } : {}) };
      const m = await callSettled(api.POST("/repos/{owner}/{repo}/milestones", { params: { path: repoRef.value }, body }));
      if (state.value === "open") list.items.unshift(m);
    }
    form.open = false;
  });
const setState = (m: Milestone, s: "open" | "closed") =>
  act(async () => {
    await callSettled(api.PATCH("/repos/{owner}/{repo}/milestones/{milestone_id}", { params: { path: mpath(m.id) }, body: { state: s } }));
    list.items.splice(list.items.indexOf(m), 1);
  });
const confirming = ref("");
const remove = (m: Milestone) =>
  act(async () => {
    await done(api.DELETE("/repos/{owner}/{repo}/milestones/{milestone_id}", { params: { path: mpath(m.id) } }));
    list.items.splice(list.items.indexOf(m), 1);
  });
</script>

<template>
  <div class="container page stack">
    <section class="box" aria-labelledby="ms-h">
      <header class="box-header">
        <h2 id="ms-h" class="sr-only">Milestones</h2>
        <nav class="states" aria-label="State">
          <RouterLink :to="milestonesLink(repoRef)" :class="{ on: state === 'open' }" :aria-current="state === 'open' ? 'page' : undefined"><Icon name="milestone" />Open</RouterLink>
          <RouterLink :to="{ ...(milestonesLink(repoRef) as object), query: { state: 'closed' } }" :class="{ on: state === 'closed' }" :aria-current="state === 'closed' ? 'page' : undefined">
            <Icon name="check" />Closed
          </RouterLink>
        </nav>
        <span class="spacer" />
        <button v-if="canWrite && !form.open" type="button" class="btn btn-small btn-primary" @click="start()"><Icon name="plus" />New milestone</button>
      </header>
      <form v-if="form.open" class="box-row editor" @submit.prevent="save">
        <div class="field">
          <label for="ms-title">Title</label>
          <input id="ms-title" v-model="form.title" class="input" required maxlength="100" autocomplete="off" />
        </div>
        <div class="field">
          <label for="ms-due">Due date <span class="muted">(optional)</span></label>
          <input id="ms-due" v-model="form.due_on" class="input due" type="date" />
        </div>
        <div class="field">
          <label for="ms-desc">Description</label>
          <textarea id="ms-desc" v-model="form.description" class="input" rows="3" maxlength="10000" />
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !form.title.trim()">{{ form.id ? "Save" : "Create milestone" }}</button>
          <button type="button" class="btn btn-small" @click="form.open = false">Cancel</button>
        </div>
      </form>
      <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="list.loading" />
      <p v-else-if="!list.items.length" class="box-empty">No {{ state }} milestones.</p>
      <ul v-else class="list">
        <li v-for="m in list.items" :key="m.id" class="box-row ms">
          <div class="main">
            <RouterLink :to="issuesLink(repoRef, { milestone: m.id, ...(m.state === 'closed' ? { state: 'closed' } : {}) })" class="title">{{ m.title }}</RouterLink>
            <p class="small" :class="overdue(m) ? 'text-danger' : 'muted'">
              <template v-if="m.state === 'closed' && m.closed_at">Closed <RelTime :at="m.closed_at" /></template>
              <template v-else-if="m.due_on">{{ overdue(m) ? "Past due" : "Due" }} {{ m.due_on }}</template>
              <template v-else>No due date</template>
            </p>
            <p v-if="m.description" class="secondary small">{{ m.description }}</p>
          </div>
          <div class="progress-col">
            <progress :value="m.closed_issues" :max="Math.max(1, m.open_issues + m.closed_issues)" :aria-label="`${m.title}: ${pct(m)}% complete`" />
            <p class="small secondary">{{ pct(m) }}% · {{ m.open_issues }} open · {{ m.closed_issues }} closed</p>
            <div v-if="canWrite" class="field-row">
              <button type="button" class="btn btn-small" @click="start(m)">Edit</button>
              <button type="button" class="btn btn-small" :disabled="busy" @click="setState(m, m.state === 'open' ? 'closed' : 'open')">{{ m.state === "open" ? "Close" : "Reopen" }}</button>
              <button v-if="confirming !== m.id" type="button" class="btn btn-small" @click="confirming = m.id">Delete</button>
              <button v-else type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(m)">Delete it?</button>
            </div>
          </div>
        </li>
      </ul>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </section>
  </div>
</template>

<style scoped>
.states {
  display: flex;
  gap: var(--space-4);
}

.states a {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
  color: var(--color-text-secondary);
  text-decoration: none;
}

.states a.on {
  color: var(--color-text-strong);
  font-weight: var(--font-weight-semibold);
}

.spacer {
  flex: 1;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.ms {
  align-items: flex-start;
  gap: var(--space-6);
}

.main {
  flex: 1;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: 2px;
}

.title {
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-strong);
}

.progress-col {
  width: 300px;
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

progress {
  width: 100%;
  height: 8px;
  accent-color: var(--color-state-open-bg);
}

.editor {
  flex-direction: column;
  align-items: stretch;
  gap: var(--space-3);
}

.due {
  width: 180px;
}
</style>
