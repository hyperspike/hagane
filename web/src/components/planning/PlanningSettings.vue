<script setup lang="ts">
// An owner's issue types and issue fields, an org's or your own: the list,
// and with write, new ones, edits, archiving and deleting. A field's
// options are edited as lines, one option a line; a line keeps the id of
// the option it was, so values set to it stay.
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { IssueField, IssueFieldKind, IssueType, IssueTypeColor } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import Loading from "@/components/Loading.vue";
import { ApiError, call } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { COLOR_NAMES, COLORS, KINDS } from "@/lib/planning";

const props = defineProps<{ org?: string; canWrite: boolean }>();

const types = ref<IssueType[]>([]);
const fields = ref<IssueField[]>([]);
const loading = ref(true);
const loadError = ref<ApiError>();
const busy = ref(false);
const error = ref("");

const o = () => ({ params: { path: { org: props.org! } } });
async function load() {
  loading.value = true;
  loadError.value = undefined;
  try {
    const [t, f] = props.org
      ? await Promise.all([call(api.GET("/orgs/{org}/issue-types", o())), call(api.GET("/orgs/{org}/issue-fields", o()))])
      : await Promise.all([call(api.GET("/user/issue-types")), call(api.GET("/user/issue-fields"))]);
    types.value = t.items;
    fields.value = f.items;
  } catch (e) {
    loadError.value = e instanceof ApiError ? e : new ApiError(0, { title: "Error", detail: String(e) });
  } finally {
    loading.value = false;
  }
}
watch(() => props.org, load, { immediate: true });

async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    await load();
    return true;
  } catch (e) {
    error.value = failure(e);
    return false;
  } finally {
    busy.value = false;
  }
}

// Types.
type TypeBody = { name?: string; description?: string; color?: IssueTypeColor; is_enabled?: boolean };
const saveType = (id: string, body: TypeBody) =>
  id
    ? props.org
      ? callSettled(api.PATCH("/orgs/{org}/issue-types/{type_id}", { params: { path: { org: props.org, type_id: id } }, body }))
      : callSettled(api.PATCH("/user/issue-types/{type_id}", { params: { path: { type_id: id } }, body }))
    : props.org
      ? callSettled(api.POST("/orgs/{org}/issue-types", { params: { path: { org: props.org } }, body: { name: "", ...body } }))
      : callSettled(api.POST("/user/issue-types", { body: { name: "", ...body } }));
const dropType = (id: string) =>
  props.org
    ? done(api.DELETE("/orgs/{org}/issue-types/{type_id}", { params: { path: { org: props.org, type_id: id } } }))
    : done(api.DELETE("/user/issue-types/{type_id}", { params: { path: { type_id: id } } }));

const tf = reactive({ open: false, id: "", name: "", description: "", color: "gray" as IssueTypeColor });
function editType(t?: IssueType) {
  Object.assign(tf, { open: true, id: t?.id ?? "", name: t?.name ?? "", description: t?.description ?? "", color: t?.color ?? "gray" });
}
async function submitType() {
  if (await act(() => saveType(tf.id, { name: tf.name.trim(), description: tf.description, color: tf.color }))) tf.open = false;
}

// Fields.
type FieldBody = { name?: string; description?: string; data_type?: IssueFieldKind; options?: { id?: string; name: string }[]; type_ids?: string[]; is_enabled?: boolean };
const saveField = (id: string, body: FieldBody) =>
  id
    ? props.org
      ? callSettled(api.PATCH("/orgs/{org}/issue-fields/{field_id}", { params: { path: { org: props.org, field_id: id } }, body }))
      : callSettled(api.PATCH("/user/issue-fields/{field_id}", { params: { path: { field_id: id } }, body }))
    : props.org
      ? callSettled(api.POST("/orgs/{org}/issue-fields", { params: { path: { org: props.org } }, body: { name: "", data_type: "text", ...body } }))
      : callSettled(api.POST("/user/issue-fields", { body: { name: "", data_type: "text", ...body } }));
const dropField = (id: string) =>
  props.org
    ? done(api.DELETE("/orgs/{org}/issue-fields/{field_id}", { params: { path: { org: props.org, field_id: id } } }))
    : done(api.DELETE("/user/issue-fields/{field_id}", { params: { path: { field_id: id } } }));

const ff = reactive({ open: false, id: "", name: "", description: "", kind: "text" as IssueFieldKind, options: "", typeIds: [] as string[] });
let was: IssueField | undefined;
function editField(f?: IssueField) {
  was = f;
  Object.assign(ff, {
    open: true,
    id: f?.id ?? "",
    name: f?.name ?? "",
    description: f?.description ?? "",
    kind: f?.data_type ?? "text",
    options: (f?.options ?? []).map((x) => x.name).join("\n"),
    typeIds: [...(f?.type_ids ?? [])],
  });
}
/** The lines as options: a line that names an old option keeps its id. */
function options() {
  const old = new Map((was?.options ?? []).map((x) => [x.name.toLowerCase(), x.id]));
  return ff.options
    .split("\n")
    .map((s) => s.trim())
    .filter(Boolean)
    .map((name) => {
      const id = old.get(name.toLowerCase());
      return id ? { id, name } : { name };
    });
}
const dropped = computed(() => {
  if (!was || ff.kind !== "single_select") return [];
  const kept = new Set(options().map((x) => x.id));
  return was.options.filter((x) => !kept.has(x.id)).map((x) => x.name);
});
async function submitField() {
  const body: FieldBody = { name: ff.name.trim(), description: ff.description, type_ids: ff.typeIds, ...(ff.kind === "single_select" ? { options: options() } : {}) };
  if (!ff.id) body.data_type = ff.kind;
  if (await act(() => saveField(ff.id, body))) ff.open = false;
}

const confirming = ref("");
const typeName = (id: string) => types.value.find((t) => t.id === id)?.name ?? "";
</script>

<template>
  <div class="stack">
    <ErrorState v-if="loadError" :error="loadError" />
    <Loading v-else-if="loading && !types.length && !fields.length" />
    <template v-else>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      <section class="box" aria-labelledby="pt-h">
        <header class="box-header">
          <h2 id="pt-h" class="h">Issue types</h2>
          <span class="spacer" />
          <button v-if="canWrite && !tf.open" type="button" class="btn btn-small btn-primary" :disabled="types.length >= 25" @click="editType()"><Icon name="plus" />New type</button>
        </header>
        <p class="box-row small secondary">An issue has one type, which whoever opens it may choose. Up to 25. An archived type stays on its issues and is given to no new one.</p>
        <form v-if="tf.open" class="box-row editor" @submit.prevent="submitType">
          <div class="preview"><LabelChip :name="tf.name || 'Type preview'" :color="COLORS[tf.color]" /></div>
          <div class="field">
            <label for="pt-name">Name</label>
            <input id="pt-name" v-model="tf.name" class="input" required maxlength="50" autocomplete="off" />
          </div>
          <div class="field">
            <label for="pt-desc">Description</label>
            <input id="pt-desc" v-model="tf.description" class="input" maxlength="200" />
          </div>
          <div class="field">
            <label for="pt-color">Colour</label>
            <select id="pt-color" v-model="tf.color" class="input narrow">
              <option v-for="c in COLOR_NAMES" :key="c" :value="c">{{ c }}</option>
            </select>
          </div>
          <div class="form-actions">
            <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !tf.name.trim()">{{ tf.id ? "Save" : "Create type" }}</button>
            <button type="button" class="btn btn-small" @click="tf.open = false">Cancel</button>
          </div>
        </form>
        <p v-if="!types.length" class="box-empty">No issue types.</p>
        <ul v-else class="list">
          <li v-for="t in types" :key="t.id" class="box-row" :class="{ archived: !t.is_enabled }">
            <span class="name"><LabelChip :name="t.name" :color="COLORS[t.color]" /></span>
            <span class="desc secondary small">{{ t.description }}</span>
            <span v-if="!t.is_enabled" class="tag tag-outline">Archived</span>
            <template v-if="canWrite">
              <button type="button" class="btn btn-small" @click="editType(t)">Edit</button>
              <button type="button" class="btn btn-small" :disabled="busy" @click="act(() => saveType(t.id, { is_enabled: !t.is_enabled }))">{{ t.is_enabled ? "Archive" : "Unarchive" }}</button>
              <button v-if="confirming !== t.id" type="button" class="btn btn-small" @click="confirming = t.id">Delete</button>
              <button v-else type="button" class="btn btn-small btn-danger" :disabled="busy" :title="`Issues of type ${t.name} will have none`" @click="act(() => dropType(t.id))">Delete {{ t.name }}?</button>
            </template>
          </li>
        </ul>
      </section>

      <section class="box" aria-labelledby="pf-h">
        <header class="box-header">
          <h2 id="pf-h" class="h">Issue fields</h2>
          <span class="spacer" />
          <button v-if="canWrite && !ff.open" type="button" class="btn btn-small btn-primary" :disabled="fields.length >= 25" @click="editField()"><Icon name="plus" />New field</button>
        </header>
        <p class="box-row small secondary">Values on issues that those who triage set: text, a number, a date, or one of a list. A field can be for some types only.</p>
        <form v-if="ff.open" class="box-row editor" @submit.prevent="submitField">
          <div class="field">
            <label for="pf-name">Name</label>
            <input id="pf-name" v-model="ff.name" class="input" required maxlength="50" autocomplete="off" />
          </div>
          <div class="field">
            <label for="pf-desc">Description</label>
            <input id="pf-desc" v-model="ff.description" class="input" maxlength="200" />
          </div>
          <div class="field">
            <label for="pf-kind">Kind</label>
            <select id="pf-kind" v-model="ff.kind" class="input narrow" :disabled="!!ff.id">
              <option v-for="(l, k) in KINDS" :key="k" :value="k">{{ l }}</option>
            </select>
            <span v-if="ff.id" class="help">A field's kind doesn't change.</span>
          </div>
          <div v-if="ff.kind === 'single_select'" class="field">
            <label for="pf-options">Options, one a line</label>
            <textarea id="pf-options" v-model="ff.options" class="input" rows="5" required />
            <span v-if="dropped.length" class="help text-danger">Removing {{ dropped.join(", ") }} clears it from every issue that has it.</span>
          </div>
          <fieldset v-if="types.length" class="field types">
            <legend>For types</legend>
            <label v-for="t in types" :key="t.id" class="choice">
              <input v-model="ff.typeIds" type="checkbox" :value="t.id" /> {{ t.name }}
            </label>
            <span class="help">None checked: every issue.</span>
          </fieldset>
          <div class="form-actions">
            <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !ff.name.trim()">{{ ff.id ? "Save" : "Create field" }}</button>
            <button type="button" class="btn btn-small" @click="ff.open = false">Cancel</button>
          </div>
        </form>
        <p v-if="!fields.length" class="box-empty">No issue fields.</p>
        <ul v-else class="list">
          <li v-for="f in fields" :key="f.id" class="box-row" :class="{ archived: !f.is_enabled }">
            <span class="name"><strong>{{ f.name }}</strong></span>
            <span class="desc secondary small">
              {{ KINDS[f.data_type] }}<template v-if="f.options.length">: {{ f.options.map((x) => x.name).join(", ") }}</template>
              <template v-if="f.type_ids.length"> · for {{ f.type_ids.map(typeName).join(", ") }}</template>
            </span>
            <span v-if="!f.is_enabled" class="tag tag-outline">Archived</span>
            <template v-if="canWrite">
              <button type="button" class="btn btn-small" @click="editField(f)">Edit</button>
              <button type="button" class="btn btn-small" :disabled="busy" @click="act(() => saveField(f.id, { is_enabled: !f.is_enabled }))">{{ f.is_enabled ? "Archive" : "Unarchive" }}</button>
              <button v-if="confirming !== f.id" type="button" class="btn btn-small" @click="confirming = f.id">Delete</button>
              <button v-else type="button" class="btn btn-small btn-danger" :disabled="busy" :title="`Every value of ${f.name} goes too`" @click="act(() => dropField(f.id))">Delete {{ f.name }}?</button>
            </template>
          </li>
        </ul>
      </section>
    </template>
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
  width: 180px;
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

.narrow {
  width: 180px;
}

.types {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2) var(--space-4);
  border: 0;
  margin: 0;
  padding: 0;
}

.types legend {
  width: 100%;
  margin-bottom: var(--space-1);
  font-weight: var(--font-weight-medium);
}
</style>
