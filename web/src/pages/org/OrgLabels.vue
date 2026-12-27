<script setup lang="ts">
// Org settings › Labels: labels every repository of the org shows. A
// change shows in every repository at once; a repository's own label of the
// same name, made first, keeps the org's hidden there.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { call } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { usePaged } from "@/lib/paged";

type OrgLabel = components["schemas"]["OrgLabel"];
const { login, can } = useOrg();
const labels = usePaged(login, (cursor) =>
  call(api.GET("/orgs/{org}/labels", { params: { path: { org: login.value }, query: { limit: 100, ...(cursor ? { cursor } : {}) } } })),
);
const canWrite = computed(() => can("org.labels.write"));
const PALETTE = ["#d73a4a", "#0075ca", "#a2eeef", "#7057ff", "#008672", "#e4e669", "#d876e3", "#fbca04", "#0e8a16", "#b60205"];
const randomColor = () => PALETTE[Math.floor(Math.random() * PALETTE.length)]!;
const form = reactive({ id: "", name: "", color: "", description: "", exclusive: false, open: false });
function start(l?: OrgLabel) {
  Object.assign(form, l ? { ...l, open: true } : { id: "", name: "", color: randomColor(), description: "", exclusive: false, open: true });
}
const busy = ref(false);
const error = ref("");
const confirming = ref("");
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
    const org = login.value;
    if (form.id) {
      const l = await callSettled(api.PATCH("/orgs/{org}/labels/{label_id}", { params: { path: { org, label_id: form.id } }, body }));
      labels.items.splice(labels.items.findIndex((x) => x.id === l.id), 1, l);
    } else {
      labels.items.push(await callSettled(api.POST("/orgs/{org}/labels", { params: { path: { org } }, body })));
    }
    form.open = false;
  });
const remove = (l: OrgLabel) =>
  act(async () => {
    await done(api.DELETE("/orgs/{org}/labels/{label_id}", { params: { path: { org: login.value, label_id: l.id } } }));
    labels.items.splice(labels.items.indexOf(l), 1);
    confirming.value = "";
  });
</script>

<template>
  <section class="box" aria-labelledby="ol-h">
    <header class="box-header">
      <h2 id="ol-h" class="h">Labels</h2>
      <span class="spacer" />
      <button v-if="canWrite && !form.open" type="button" class="btn btn-small btn-primary" @click="start()"><Icon name="plus" />New label</button>
    </header>
    <p class="box-row small secondary">These labels show in every repository of the organization, and a change shows in all of them at once. A repository's own label of the same name keeps the organization's hidden there.</p>
    <form v-if="form.open" class="box-row editor" @submit.prevent="save">
      <div class="preview"><LabelChip :name="form.name || 'Label preview'" :color="colorOk ? form.color : '#808080'" /></div>
      <label class="field">Name <input v-model="form.name" class="input" required maxlength="50" /></label>
      <label class="field">Description <input v-model="form.description" class="input" maxlength="200" /></label>
      <label class="field">Colour
        <span class="row"><input v-model="form.color" class="input" required pattern="#?[0-9a-fA-F]{6}" autocomplete="off" spellcheck="false" />
          <button type="button" class="btn icon-btn" aria-label="Another colour" @click="form.color = randomColor()"><Icon name="sync" /></button></span>
      </label>
      <label class="check"><input v-model="form.exclusive" type="checkbox" /> Exclusive: an issue has one label of its scope</label>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !form.name.trim() || !colorOk">{{ form.id ? "Save" : "Create label" }}</button>
        <button type="button" class="btn btn-small" @click="form.open = false">Cancel</button>
      </div>
    </form>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
    <ErrorState v-if="labels.error" :error="labels.error" />
    <Loading v-else-if="labels.loading" />
    <p v-else-if="!labels.items.length" class="box-empty">No organization labels yet.</p>
    <ul v-else class="list">
      <li v-for="l in labels.items" :key="l.id" class="box-row">
        <span class="name"><LabelChip :name="l.name" :color="l.color" /></span>
        <span class="desc secondary small">{{ l.description }}</span>
        <span v-if="l.exclusive" class="tag tag-outline">Exclusive</span>
        <template v-if="canWrite">
          <button type="button" class="btn btn-small" @click="start(l)">Edit</button>
          <button v-if="confirming !== l.id" type="button" class="btn btn-small" @click="confirming = l.id">Delete</button>
          <button v-else type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(l)">Delete {{ l.name }} from every repository?</button>
        </template>
      </li>
    </ul>
    <LoadMore v-if="labels.next" :loading="labels.loadingMore" @more="labels.more" />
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

.row {
  display: flex;
  gap: var(--space-1);
}
</style>
