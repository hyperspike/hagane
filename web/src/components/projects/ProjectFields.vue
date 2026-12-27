<script setup lang="ts">
// A project's own fields: their names, a select's options (in order, with
// colours, which a board's columns show), an iteration field's iterations,
// and new ones. A field's kind doesn't change. An option taken away takes
// its values with it, as a deleted field does all of its own.
import { reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { call } from "@/lib/load";
import type { IssueTypeColor, ProjectField, ProjectFieldKind } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { COLOR_NAMES, COLORS } from "@/lib/planning";
import { createField, deleteField, refusal, updateField, type ProjectAt } from "@/lib/projectCalls";
import IterationSettings from "./IterationSettings.vue";

const props = defineProps<{ at: ProjectAt; fields: ProjectField[]; canWrite: boolean }>();
const emit = defineEmits<{ changed: [fields: ProjectField[]] }>();

const KINDS: Record<ProjectFieldKind, string> = { text: "Text", number: "Number", date: "Date", single_select: "Single select", iteration: "Iteration" };
type Opt = { id?: string; name: string; color: IssueTypeColor; description: string };

const busy = ref(false);
const error = ref("");
const status = ref("");
async function act(f: () => Promise<void>, ok: string) {
  busy.value = true;
  error.value = "";
  status.value = "";
  try {
    await f();
    status.value = ok;
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
const put = (f: ProjectField) => emit("changed", props.fields.map((x) => (x.id === f.id ? f : x)));

// One field open for editing at a time.
const edit = reactive({ id: "", name: "", options: [] as Opt[], sure: false });
function open(f: ProjectField) {
  if (edit.id === f.id) {
    edit.id = "";
    return;
  }
  Object.assign(edit, { id: f.id, name: f.name, sure: false, options: f.options.map((o) => ({ id: o.id, name: o.name, color: o.color, description: o.description })) });
}
const shift = (list: Opt[], k: number, by: -1 | 1) => {
  const j = k + by;
  if (j < 0 || j >= list.length) return;
  [list[k], list[j]] = [list[j]!, list[k]!];
};
const lostOptions = (f: ProjectField) => f.options.filter((o) => !edit.options.some((x) => x.id === o.id)).map((o) => o.name);
const save = (f: ProjectField) =>
  act(async () => {
    const body = { name: edit.name.trim(), ...(f.data_type === "single_select" ? { options: edit.options.map((o) => ({ ...o, name: o.name.trim() })) } : {}) };
    put(await updateField(props.at, f.id, body));
    edit.id = "";
  }, `Saved ${edit.name.trim()}.`);
const remove = (f: ProjectField) =>
  act(async () => {
    await deleteField(props.at, f.id);
    emit(
      "changed",
      props.fields.filter((x) => x.id !== f.id),
    );
    edit.id = "";
  }, `Deleted ${f.name}.`);

// A new field.
const fresh = reactive({ open: false, name: "", kind: "single_select" as ProjectFieldKind, options: [{ name: "", color: "gray", description: "" }] as Opt[], days: 14, start: "", cadence: "" });
// The owner's cadences (D10), which a new iteration field may follow.
const cadences = ref<components["schemas"]["Cadence"][]>([]);
watch(
  () => fresh.open && fresh.kind === "iteration",
  async (on) => {
    if (!on || cadences.value.length) return;
    cadences.value = await call(api.GET("/orgs/{org}/cadences", { params: { path: { org: props.at.owner } } }))
      .then((r) => r.items)
      .catch(() => []);
  },
);
const create = () =>
  act(async () => {
    const f = await createField(props.at, {
      name: fresh.name.trim(),
      data_type: fresh.kind,
      ...(fresh.kind === "single_select" ? { options: fresh.options.filter((o) => o.name.trim()).map((o) => ({ ...o, name: o.name.trim() })) } : {}),
      ...(fresh.kind === "iteration" && fresh.cadence ? { cadence_id: fresh.cadence } : {}),
      ...(fresh.kind === "iteration" && !fresh.cadence ? { configuration: { duration: fresh.days, ...(fresh.start ? { start_date: fresh.start } : {}) } } : {}),
    });
    emit("changed", [...props.fields, f]);
    Object.assign(fresh, { open: false, name: "", options: [{ name: "", color: "gray", description: "" }] });
  }, `Made ${fresh.name.trim()}.`);
</script>

<template>
  <section class="stack" aria-labelledby="pf-head">
    <div class="toolbar">
      <h2 id="pf-head" class="h-section">Fields</h2>
      <span class="spacer" />
      <button v-if="canWrite" type="button" class="btn btn-small" :aria-expanded="fresh.open" :disabled="fields.length >= 50" @click="fresh.open = !fresh.open"><Icon name="plus" />New field</button>
    </div>
    <p class="small muted">The issue's own data (title, assignees, labels, milestone, repository, type and the owner's issue fields) are columns too, without being made here.</p>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <p v-if="status" class="small text-success" role="status">{{ status }}</p>

    <form v-if="fresh.open" class="box form" aria-label="New field" @submit.prevent="create">
      <div class="field-row">
        <div class="field grow">
          <label for="pf-new-name">Name</label>
          <input id="pf-new-name" v-model="fresh.name" class="input" maxlength="50" required autofocus />
        </div>
        <div class="field">
          <label for="pf-new-kind">Kind</label>
          <select id="pf-new-kind" v-model="fresh.kind" class="input">
            <option v-for="(l, k) in KINDS" :key="k" :value="k">{{ l }}</option>
          </select>
        </div>
      </div>
      <fieldset v-if="fresh.kind === 'single_select'" class="field">
        <legend class="label">Options</legend>
        <div v-for="(o, k) in fresh.options" :key="k" class="option">
          <label :for="`pf-new-o-${k}`" class="sr-only">Option {{ k + 1 }}</label>
          <input :id="`pf-new-o-${k}`" v-model="o.name" class="input input-small grow" maxlength="50" :required="k === 0" />
          <label :for="`pf-new-c-${k}`" class="sr-only">Colour of option {{ k + 1 }}</label>
          <select :id="`pf-new-c-${k}`" v-model="o.color" class="input input-small">
            <option v-for="c in COLOR_NAMES" :key="c" :value="c">{{ c }}</option>
          </select>
          <button type="button" class="btn btn-small icon-btn" :aria-label="`Remove option ${k + 1}`" :disabled="fresh.options.length === 1" @click="fresh.options.splice(k, 1)"><Icon name="x" /></button>
        </div>
        <button type="button" class="btn btn-small add-opt" :disabled="fresh.options.length >= 50" @click="fresh.options.push({ name: '', color: 'gray', description: '' })"><Icon name="plus" />Add an option</button>
      </fieldset>
      <div v-if="fresh.kind === 'iteration' && cadences.length" class="field-row">
        <label for="pf-new-cadence">Iterations</label>
        <select id="pf-new-cadence" v-model="fresh.cadence" class="input input-small">
          <option value="">Its own</option>
          <option v-for="c in cadences" :key="c.id" :value="c.id">The organization's {{ c.title }} ({{ c.weeks }} weeks)</option>
        </select>
      </div>
      <div v-if="fresh.kind === 'iteration' && !fresh.cadence" class="field-row">
        <label for="pf-new-days">Each iteration lasts</label>
        <input id="pf-new-days" v-model.number="fresh.days" class="input input-small num" type="number" min="1" max="365" />
        <span>days, from</span>
        <label for="pf-new-start" class="sr-only">The first's start</label>
        <input id="pf-new-start" v-model="fresh.start" class="input input-small" type="date" />
        <span class="small muted">It starts with three.</span>
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !fresh.name.trim()">Make the field</button>
        <button type="button" class="btn" @click="fresh.open = false">Cancel</button>
      </div>
    </form>

    <ul class="box list">
      <li v-for="f in fields" :key="f.id" class="box-row field-item">
        <div class="line">
          <strong>{{ f.name }}</strong>
          <span class="muted small">{{ KINDS[f.data_type] }}</span>
          <span v-if="f.data_type === 'single_select'" class="swatches small">
            <span v-for="o in f.options" :key="o.id" class="swatch"><span class="dot" :style="{ background: COLORS[o.color] }" aria-hidden="true" />{{ o.name }}</span>
          </span>
          <span class="spacer" />
          <button v-if="canWrite" type="button" class="btn btn-small" :aria-expanded="edit.id === f.id" @click="open(f)"><Icon name="pencil" />Edit</button>
        </div>
        <div v-if="edit.id === f.id" class="stack edit">
          <form class="stack" @submit.prevent="save(f)">
            <div class="field">
              <label :for="`pf-name-${f.id}`">Name</label>
              <input :id="`pf-name-${f.id}`" v-model="edit.name" class="input input-small" maxlength="50" required />
            </div>
            <fieldset v-if="f.data_type === 'single_select'" class="field">
              <legend class="label">Options, in order</legend>
              <div v-for="(o, k) in edit.options" :key="o.id ?? `n${k}`" class="option">
                <label :for="`pf-o-${f.id}-${k}`" class="sr-only">Option {{ k + 1 }}</label>
                <input :id="`pf-o-${f.id}-${k}`" v-model="o.name" class="input input-small grow" maxlength="50" required />
                <label :for="`pf-c-${f.id}-${k}`" class="sr-only">Colour of {{ o.name }}</label>
                <select :id="`pf-c-${f.id}-${k}`" v-model="o.color" class="input input-small">
                  <option v-for="c in COLOR_NAMES" :key="c" :value="c">{{ c }}</option>
                </select>
                <label :for="`pf-d-${f.id}-${k}`" class="sr-only">Description of {{ o.name }}</label>
                <input :id="`pf-d-${f.id}-${k}`" v-model="o.description" class="input input-small grow" maxlength="255" placeholder="Description" />
                <button type="button" class="btn btn-small icon-btn" :aria-label="`Move ${o.name} up`" :disabled="k === 0" @click="shift(edit.options, k, -1)"><Icon name="arrow-up" /></button>
                <button type="button" class="btn btn-small icon-btn" :aria-label="`Move ${o.name} down`" :disabled="k === edit.options.length - 1" @click="shift(edit.options, k, 1)">
                  <Icon name="arrow-down" />
                </button>
                <button type="button" class="btn btn-small icon-btn" :aria-label="`Remove ${o.name}`" :disabled="edit.options.length === 1" @click="edit.options.splice(k, 1)"><Icon name="x" /></button>
              </div>
              <button type="button" class="btn btn-small add-opt" :disabled="edit.options.length >= 50" @click="edit.options.push({ name: '', color: 'gray', description: '' })"><Icon name="plus" />Add an option</button>
              <p v-if="lostOptions(f).length" class="small text-attention">Saving takes away {{ lostOptions(f).join(", ") }}, and the items set to it lose their value.</p>
            </fieldset>
            <div class="form-actions">
              <button type="submit" class="btn btn-small" :disabled="busy || !edit.name.trim()">Save</button>
              <button type="button" class="btn btn-small" @click="edit.id = ''">Cancel</button>
            </div>
          </form>
          <p v-if="f.data_type === 'iteration' && f.cadence_id" class="small muted">Its iterations are the organization's cadence's, and change there.</p>
          <IterationSettings v-if="f.data_type === 'iteration'" :at="at" :field="f" :can-write="canWrite && !f.cadence_id" @changed="put" />
          <div class="danger">
            <button v-if="!edit.sure" type="button" class="btn btn-small text-danger" @click="edit.sure = true"><Icon name="trash" />Delete {{ f.name }}</button>
            <span v-else class="field-row small">
              Every item loses its {{ f.name }}, and views stop using it.
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(f)">Delete</button>
              <button type="button" class="btn btn-small" @click="edit.sure = false">Keep it</button>
            </span>
          </div>
        </div>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.field-item {
  flex-direction: column;
  align-items: stretch;
}

.line {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.swatches {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.swatch {
  display: inline-flex;
  align-items: center;
  gap: 4px;
}

.dot {
  width: 10px;
  height: 10px;
  border-radius: 50%;
}

.edit {
  padding: var(--space-2) 0;
}

.option {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
  align-items: center;
  margin-bottom: var(--space-1);
}

.add-opt {
  align-self: flex-start;
}

.grow {
  flex: 1;
  min-width: 8rem;
}

.num {
  width: 5rem;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.icon-btn {
  padding: 0 6px;
}

.danger {
  padding-top: var(--space-2);
  border-top: var(--border-width) solid var(--color-border-subtle);
}
</style>
