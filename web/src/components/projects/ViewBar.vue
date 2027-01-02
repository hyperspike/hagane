<script setup lang="ts">
// A project's views as tabs, and the shown view's filter and settings.
// The filter applies as soon as it is entered, in the project's order
// until it is saved into the view; anyone can try one, those who may
// write save it. The view's other settings (its name, layout, grouping,
// sort, columns, slices and dates) are saved as they are chosen, by those
// who may write.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import type { ProjectField, ProjectView, ProjectViewInput, ProjectViewLayout } from "@/api/types";
import Icon from "@/components/Icon.vue";
import type { IconName } from "@/icons.gen";
import { projectLink } from "@/lib/links";
import { createView, deleteView, refusal, updateView, type ProjectAt } from "@/lib/projectCalls";
import { boardFieldOf, columnKey, hiddenLanes, withHidden } from "@/lib/columns";
import { allColumns, laneFields, lanesOf, roadmapSource, type IssueFieldRef } from "@/lib/projects";

const props = defineProps<{
  at: ProjectAt;
  views: ProjectView[];
  view: ProjectView;
  fields: ProjectField[];
  issueRefs: IssueFieldRef[];
  canWrite: boolean;
  filter: string;
  dirty: boolean;
}>();
const emit = defineEmits<{ apply: [filter: string]; changed: [v: ProjectView]; added: [v: ProjectView]; deleted: [n: number] }>();
const router = useRouter();

const LAYOUTS: { id: ProjectViewLayout; name: string; icon: IconName }[] = [
  { id: "table", name: "Table", icon: "table" },
  { id: "board", name: "Board", icon: "project" },
  { id: "roadmap", name: "Roadmap", icon: "project-roadmap" },
];
const iconOf = (l: ProjectViewLayout) => LAYOUTS.find((x) => x.id === l)!.icon;

const text = ref(props.filter);
watch(
  () => props.filter,
  (f) => (text.value = f),
);
const error = ref("");
const busy = ref(false);
const open = ref(false);
const name = ref(props.view.name);
watch(
  () => props.view,
  (v) => (name.value = v.name),
);

async function save(body: ProjectViewInput) {
  busy.value = true;
  error.value = "";
  try {
    emit("changed", await updateView(props.at, props.view.number, body));
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
const saveFilter = () => save({ filter: text.value.trim() });
async function add() {
  busy.value = true;
  error.value = "";
  try {
    // As the project's first view, and GitHub's: the title, assignees and Status.
    const status = props.fields.find((f) => f.name === "Status" && f.data_type === "single_select");
    const fields = ["title", "assignees", ...(status ? [status.id] : [])];
    const v = await createView(props.at, { name: `View ${props.views.length + 1}`, layout: "table", fields });
    emit("added", v);
    void router.push(projectLink(props.at.owner, props.at.project_number, v.number));
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}
const sure = ref(false);
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await deleteView(props.at, props.view.number);
    sure.value = false;
    open.value = false;
    emit("deleted", props.view.number);
  } catch (e) {
    error.value = refusal(e);
  } finally {
    busy.value = false;
  }
}

const lanes = computed(() => laneFields(props.fields));
// A board's hidden columns, to show again.
const boardField = computed(() => boardFieldOf(props.fields, props.view.column_field));
const hidden = computed(() => (boardField.value ? hiddenLanes(lanesOf(boardField.value), props.view.hidden_columns ?? []) : []));
const unhide = (key: string) => save({ hidden_columns: withHidden(props.view.hidden_columns ?? [], key, false) });
const columns = computed(() => allColumns(props.fields, props.issueRefs));
// What a view groups by (a board's swimlanes): not the title nor a text
// field, and on a board not its own columns' field.
const groupable = computed(() =>
  columns.value.filter(
    (c) => c.key !== "title" && (c.kind !== "field" || c.field.data_type !== "text") && !(props.view.layout === "board" && c.key === boardField.value?.id),
  ),
);
// The API sorts by neither links nor progress.
const UNSORTED = ["linked_pull_requests", "parent_issue", "sub_issues_progress", "reviewers"];
const sortable = computed(() => [
  ...columns.value.filter((c) => !UNSORTED.includes(c.key)),
  { key: "number", name: "Number" },
  { key: "created", name: "Created" },
  { key: "updated", name: "Updated" },
]);
const shown = computed(() => props.view.fields);
// The columns shown, in order; the title can't be hidden.
function toggle(key: string, on: boolean) {
  const keep = shown.value.length ? shown.value : ["title", "assignees", ...props.fields.map((f) => f.id)];
  const next = on ? [...keep, key] : keep.filter((k) => k !== key);
  void save({ fields: next.includes("title") ? next : ["title", ...next] });
}
function shift(key: string, by: -1 | 1) {
  const list = [...shown.value];
  const k = list.indexOf(key);
  const j = k + by;
  if (k < 0 || j < 0 || j >= list.length) return;
  [list[k], list[j]] = [list[j]!, list[k]!];
  void save({ fields: list });
}
const dateKeys = computed(() => [
  ...props.fields.filter((f) => f.data_type === "date").map((f) => ({ key: f.id, name: f.name })),
  ...props.issueRefs.filter((f) => f.data_type === "date").map((f) => ({ key: `issue_field:${f.id}`, name: `${f.name} (issue field)` })),
]);
const roadmap = computed(() => roadmapSource(props.view.fields, props.fields, props.issueRefs));
// A roadmap names its dates first among its fields: start, then target; or its iteration field.
function setDates(start: string, end: string) {
  const dated = new Set([...dateKeys.value.map((d) => d.key), ...props.fields.filter((f) => f.data_type === "iteration").map((f) => f.id)]);
  const rest = props.view.fields.filter((k) => !dated.has(k));
  void save({ fields: [...[start, end].filter(Boolean), ...(rest.length ? rest : ["title"])] });
}
const startKey = computed(() => (roadmap.value.kind === "dates" ? roadmap.value.start.key : roadmap.value.kind === "iteration" ? roadmap.value.field.id : ""));
const endKey = computed(() => (roadmap.value.kind === "dates" ? (roadmap.value.end?.key ?? "") : ""));
const val = (e: Event) => (e.target as HTMLSelectElement).value;
</script>

<template>
  <div class="view-bar">
    <nav class="tabs" aria-label="Views">
      <RouterLink
        v-for="v in views"
        :key="v.number"
        :to="projectLink(at.owner, at.project_number, v.number)"
        class="tab"
        :class="{ active: v.number === view.number }"
        :aria-current="v.number === view.number ? 'page' : undefined"
      >
        <Icon :name="iconOf(v.layout)" />{{ v.name }}
      </RouterLink>
      <button v-if="canWrite" type="button" class="tab add" :disabled="busy || views.length >= 50" @click="add"><Icon name="plus" />New view</button>
    </nav>
    <div class="toolbar">
      <form class="filter" role="search" @submit.prevent="emit('apply', text.trim())">
        <label for="pv-filter" class="sr-only">Filter the items</label>
        <Icon name="filter" class="muted" />
        <input id="pv-filter" v-model="text" class="input" placeholder="Filter by keyword or by field: status:Todo assignee:@me -label:bug" maxlength="1024" autocomplete="off" spellcheck="false" />
      </form>
      <template v-if="dirty">
        <button v-if="canWrite" type="button" class="btn" :disabled="busy" @click="saveFilter">Save</button>
        <button type="button" class="btn" :disabled="busy" @click="emit('apply', view.filter)">Discard</button>
      </template>
      <button type="button" class="btn" :aria-expanded="open" aria-controls="pv-settings" @click="open = !open"><Icon name="gear" />View</button>
    </div>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <p v-if="dirty" class="small muted">This filter isn't the view's own yet: the items are in the project's order until it is saved.</p>

    <section v-if="open" id="pv-settings" class="box settings" aria-label="The view's settings">
      <p v-if="!canWrite" class="small muted pad">Only those who may write to the project change its views.</p>
      <fieldset class="grid" :disabled="!canWrite || busy">
        <form class="field" @submit.prevent="save({ name: name.trim() })">
          <label for="pv-name">Name</label>
          <span class="field-row">
            <input id="pv-name" v-model="name" class="input input-small" maxlength="100" required />
            <button type="submit" class="btn btn-small" :disabled="!name.trim() || name.trim() === view.name">Rename</button>
          </span>
        </form>
        <div class="field">
          <span class="label" id="pv-layout">Layout</span>
          <span class="btn-group" role="group" aria-labelledby="pv-layout">
            <button v-for="l in LAYOUTS" :key="l.id" type="button" class="btn btn-small" :class="{ active: view.layout === l.id }" :aria-pressed="view.layout === l.id" @click="save({ layout: l.id })">
              <Icon :name="l.icon" />{{ l.name }}
            </button>
          </span>
        </div>
        <div v-if="view.layout === 'board'" class="field">
          <label for="pv-column">Columns by</label>
          <select id="pv-column" class="input input-small" :value="view.column_field ?? ''" @change="save({ column_field: val($event) })">
            <option value="">Status, or the first select field</option>
            <option v-for="f in lanes" :key="f.id" :value="f.id">{{ f.name }}</option>
          </select>
        </div>
        <div class="field">
          <label for="pv-group">{{ view.layout === "board" ? "Swimlanes" : "Group by" }}</label>
          <select id="pv-group" class="input input-small" :value="view.group_by ?? ''" @change="save({ group_by: val($event) })">
            <option value="">None</option>
            <option v-for="c in groupable" :key="c.key" :value="c.key">{{ c.name }}</option>
          </select>
        </div>
        <div class="field">
          <label for="pv-sort">Sort by</label>
          <span class="field-row">
            <select id="pv-sort" class="input input-small" :value="view.sort_by ?? ''" @change="save({ sort_by: val($event) })">
              <option value="">The view's own order</option>
              <option v-for="c in sortable" :key="c.key" :value="c.key">{{ c.name }}</option>
            </select>
            <label for="pv-dir" class="sr-only">Direction</label>
            <select id="pv-dir" class="input input-small" :value="view.sort_direction" :disabled="!view.sort_by" @change="save({ sort_direction: val($event) as 'asc' | 'desc' })">
              <option value="asc">Ascending</option>
              <option value="desc">Descending</option>
            </select>
          </span>
        </div>
        <div class="field">
          <label for="pv-slice">Slice by</label>
          <select id="pv-slice" class="input input-small" :value="view.slice_by ?? ''" @change="save({ slice_by: val($event) })">
            <option value="">None</option>
            <option v-for="f in lanes" :key="f.id" :value="f.id">{{ f.name }}</option>
          </select>
        </div>
        <template v-if="view.layout === 'roadmap'">
          <div class="field">
            <label for="pv-start">Bars from</label>
            <select id="pv-start" class="input input-small" :value="startKey" @change="setDates(val($event), roadmap.kind === 'dates' ? endKey : '')">
              <option v-for="d in dateKeys" :key="d.key" :value="d.key">{{ d.name }}</option>
              <option v-for="f in fields.filter((x) => x.data_type === 'iteration')" :key="f.id" :value="f.id">{{ f.name }} (iteration)</option>
            </select>
          </div>
          <div v-if="roadmap.kind === 'dates'" class="field">
            <label for="pv-end">Bars to</label>
            <select id="pv-end" class="input input-small" :value="endKey" @change="setDates(startKey, val($event))">
              <option value="">The same day</option>
              <option v-for="d in dateKeys.filter((x) => x.key !== startKey)" :key="d.key" :value="d.key">{{ d.name }}</option>
            </select>
          </div>
        </template>
      </fieldset>
      <fieldset v-if="view.layout === 'board' && hidden.length" class="field cols" :disabled="!canWrite || busy">
        <legend class="label">Hidden columns</legend>
        <ul class="col-list">
          <li v-for="l in hidden" :key="l.key">
            <span>{{ l.name }}</span>
            <button type="button" class="btn btn-small" @click="unhide(columnKey(l))"><Icon name="eye" />Show</button>
          </li>
        </ul>
      </fieldset>
      <fieldset v-if="view.layout !== 'roadmap'" class="field cols" :disabled="!canWrite || busy">
        <legend class="label">{{ view.layout === "board" ? "Shown on cards" : "Columns" }}</legend>
        <ul class="col-list">
          <li v-for="c in columns" :key="c.key">
            <label class="choice">
              <input type="checkbox" :checked="c.key === 'title' || (shown.length ? shown.includes(c.key) : ['title', 'assignees'].includes(c.key) || c.kind === 'field')" :disabled="c.key === 'title'" @change="toggle(c.key, ($event.target as HTMLInputElement).checked)" />
              <span>{{ c.name }}<span v-if="c.kind === 'issue_field'" class="muted"> (issue field)</span></span>
            </label>
            <span v-if="shown.includes(c.key)" class="order">
              <button type="button" class="btn btn-small icon-btn" :aria-label="`Move ${c.name} earlier`" @click="shift(c.key, -1)"><Icon name="arrow-up" /></button>
              <button type="button" class="btn btn-small icon-btn" :aria-label="`Move ${c.name} later`" @click="shift(c.key, 1)"><Icon name="arrow-down" /></button>
            </span>
          </li>
        </ul>
      </fieldset>
      <div v-if="canWrite" class="pad danger">
        <button v-if="!sure" type="button" class="btn btn-small text-danger" :disabled="views.length <= 1" @click="sure = true"><Icon name="trash" />Delete this view</button>
        <span v-else class="field-row small">
          Delete {{ view.name }}? Its order goes with it; the items stay.
          <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove">Delete</button>
          <button type="button" class="btn btn-small" @click="sure = false">Keep it</button>
        </span>
      </div>
    </section>
  </div>
</template>

<style scoped>
.view-bar {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.tabs {
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.tab.add {
  border: 0;
  border-bottom: var(--border-tab-active) solid transparent;
  background: none;
  color: var(--color-text-secondary);
  cursor: pointer;
}

.toolbar {
  gap: var(--space-2);
}

.filter {
  flex: 1;
  min-width: 240px;
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.filter .input {
  flex: 1;
}

.settings {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-3) 0;
}

.pad {
  margin: 0;
  padding: 0 var(--space-4);
}

.grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: var(--space-3) var(--space-4);
  margin: 0;
  padding: 0 var(--space-4);
  border: 0;
}

.cols {
  padding: 0 var(--space-4);
}

.col-list {
  margin: 0;
  padding: 0;
  list-style: none;
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(240px, 1fr));
  gap: var(--space-1) var(--space-4);
}

.col-list li {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
}

.order {
  display: inline-flex;
  gap: 2px;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.icon-btn {
  padding: 0 6px;
}

.danger {
  padding-top: var(--space-3);
  border-top: var(--border-width) solid var(--color-border-subtle);
}
</style>
