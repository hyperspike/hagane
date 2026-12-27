<script setup lang="ts">
// A repo's labels, each with how to find its issues; with repo.labels.write,
// new labels, edits, archiving and deleting.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { Label } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { issuesLink } from "@/lib/links";
import { call } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const labels = usePaged(repoRef, (cursor) =>
  call(api.GET("/repos/{owner}/{repo}/labels", { params: { path: repoRef.value, query: { limit: 100, ...(cursor ? { cursor } : {}) } } })),
);
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.labels.write"));
const shown = computed(() => [...labels.items].sort((a, b) => Number(a.archived) - Number(b.archived) || a.name.localeCompare(b.name)));

const PALETTE = ["#d73a4a", "#0075ca", "#a2eeef", "#7057ff", "#008672", "#e4e669", "#d876e3", "#fbca04", "#0e8a16", "#b60205"];
const randomColor = () => PALETTE[Math.floor(Math.random() * PALETTE.length)]!;
const form = reactive({ id: "", name: "", color: "", description: "", exclusive: false, open: false });
function start(l?: Label) {
  Object.assign(form, l ? { id: l.id, name: l.name, color: l.color, description: l.description, exclusive: l.exclusive } : { id: "", name: "", color: randomColor(), description: "", exclusive: false });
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
const colorOk = computed(() => /^#[0-9a-fA-F]{6}$/.test(form.color));
const save = () =>
  act(async () => {
    const body = { name: form.name.trim(), color: form.color.toLowerCase(), description: form.description, exclusive: form.exclusive };
    if (form.id) {
      const l = await callSettled(api.PATCH("/repos/{owner}/{repo}/labels/{label_id}", { params: { path: { ...repoRef.value, label_id: form.id } }, body }));
      labels.items.splice(labels.items.findIndex((x) => x.id === l.id), 1, l);
    } else {
      labels.items.push(await callSettled(api.POST("/repos/{owner}/{repo}/labels", { params: { path: repoRef.value }, body })));
    }
    form.open = false;
  });
const archive = (l: Label, archived: boolean) =>
  act(async () => {
    const u = await callSettled(api.PATCH("/repos/{owner}/{repo}/labels/{label_id}", { params: { path: { ...repoRef.value, label_id: l.id } }, body: { archived } }));
    labels.items.splice(labels.items.indexOf(l), 1, u);
  });
const confirming = ref("");
const remove = (l: Label) =>
  act(async () => {
    await done(api.DELETE("/repos/{owner}/{repo}/labels/{label_id}", { params: { path: { ...repoRef.value, label_id: l.id } } }));
    labels.items.splice(labels.items.indexOf(l), 1);
    confirming.value = "";
  });
</script>

<template>
  <div class="container page stack">
    <section class="box" aria-labelledby="labels-h">
      <header class="box-header">
        <h2 id="labels-h" class="h">Labels</h2>
        <span class="spacer" />
        <button v-if="canWrite && !form.open" type="button" class="btn btn-small btn-primary" @click="start()"><Icon name="plus" />New label</button>
      </header>
      <form v-if="form.open" class="box-row editor" @submit.prevent="save">
        <div class="preview"><LabelChip :name="form.name || 'Label preview'" :color="colorOk ? form.color : '#808080'" /></div>
        <div class="field">
          <label for="lb-name">Name</label>
          <input id="lb-name" v-model="form.name" class="input" required maxlength="50" autocomplete="off" />
        </div>
        <div class="field">
          <label for="lb-desc">Description</label>
          <input id="lb-desc" v-model="form.description" class="input" maxlength="200" />
        </div>
        <div class="field color">
          <label for="lb-color">Colour</label>
          <div class="field-row">
            <input id="lb-color" v-model="form.color" class="input" required pattern="#?[0-9a-fA-F]{6}" autocomplete="off" spellcheck="false" />
            <button type="button" class="btn icon-btn" aria-label="Pick a colour" title="Another colour" @click="form.color = randomColor()"><Icon name="sync" /></button>
          </div>
        </div>
        <label class="choice">
          <input v-model="form.exclusive" type="checkbox" />
          <span><strong>Exclusive</strong> <span class="help">One label of its scope per issue: kind/bug and kind/feature never together.</span></span>
        </label>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !form.name.trim() || !colorOk">{{ form.id ? "Save" : "Create label" }}</button>
          <button type="button" class="btn btn-small" @click="form.open = false">Cancel</button>
        </div>
      </form>
      <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
      <ErrorState v-if="labels.error" :error="labels.error" />
      <Loading v-else-if="labels.loading" />
      <p v-else-if="!labels.items.length" class="box-empty">No labels yet.</p>
      <ul v-else class="list">
        <li v-for="l in shown" :key="l.id" class="box-row" :class="{ archived: l.archived }">
          <span class="name"><LabelChip :name="l.name" :color="l.color" :to="issuesLink(repoRef, { labels: l.name })" /></span>
          <span class="desc secondary small">{{ l.description }}</span>
          <span v-if="l.exclusive" class="tag tag-outline">Exclusive</span>
          <span v-if="l.archived" class="tag tag-outline">Archived</span>
          <span v-if="l.org" class="tag tag-outline" :title="`${repoRef.owner}'s label: change it in the organization's settings`">Organization</span>
          <template v-if="canWrite">
            <button v-if="!l.org" type="button" class="btn btn-small" @click="start(l)">Edit</button>
            <button type="button" class="btn btn-small" :disabled="busy" @click="archive(l, !l.archived)">{{ l.archived ? "Unarchive" : "Archive" }}</button>
            <template v-if="!l.org">
              <button v-if="confirming !== l.id" type="button" class="btn btn-small" @click="confirming = l.id">Delete</button>
              <button v-else type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(l)">Delete {{ l.name }}?</button>
            </template>
          </template>
        </li>
      </ul>
      <LoadMore v-if="labels.next" :loading="labels.loadingMore" @more="labels.more" />
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
  font-weight: var(--font-weight-medium);
}

.spacer {
  flex: 1;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.name {
  width: 220px;
  flex-shrink: 0;
}

.desc {
  flex: 1;
  min-width: 0;
}

.archived .name {
  opacity: 0.6;
}

.editor {
  flex-direction: column;
  align-items: stretch;
  gap: var(--space-3);
}

.preview {
  min-height: 20px;
}

.color .input {
  width: 120px;
}

.icon-btn {
  padding: 0 8px;
}
</style>
