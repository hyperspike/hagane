<script setup lang="ts">
// A project's table layout: a row an item, a column a field of the view's,
// cells edited in place. Grouped by a select or iteration field, each
// group pages on its own query, the API counts them all in one call, and
// moving a row into another group sets that field. Grouped by anything else, the groups are
// of the rows loaded, and are counted only once every row is. A row moves
// by its handle: dragged, or with Space and the arrow keys.
import { computed, reactive } from "vue";
import type { ProjectItem } from "@/api/types";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import ErrorState from "@/components/ErrorState.vue";
import { useLanes } from "@/lib/lanes";
import { useMover } from "@/lib/mover";
import { refusal, updateItem } from "@/lib/projectCalls";
import { setCell, type ProjectCtx } from "@/lib/projectPage";
import {
  ALL_LANE,
  afterFor,
  canReorder,
  columnOf,
  columnsOf,
  groupBy,
  issueFieldsSeen,
  itemTitle,
  laneFields,
  lanesOf,
  moveWrite,
  valueOf,
  type Column,
} from "@/lib/projects";
import AddItem from "./AddItem.vue";
import ItemCell from "./ItemCell.vue";

const props = defineProps<{ ctx: ProjectCtx }>();
const emit = defineEmits<{ open: [it: ProjectItem] }>();
const v = computed(() => props.ctx.view);

const laneField = computed(() => laneFields(props.ctx.fields).find((f) => f.id === v.value.group_by));
const specs = computed(() => (laneField.value ? lanesOf(laneField.value) : [ALL_LANE]));
const lanes = useLanes(() => ({
  at: props.ctx.at,
  view: props.ctx.dirty ? undefined : v.value.number,
  q: props.ctx.q,
  archived: props.ctx.archived,
  specs: specs.value,
  countsBy: laneField.value?.id,
}));
const loaded = computed(() => lanes.lanes.flatMap((l) => l.items));
const issueRefs = computed(() => issueFieldsSeen(loaded.value, props.ctx.issueDefs));
const columns = computed(() => columnsOf(v.value.fields, props.ctx.fields, issueRefs.value));
// Grouped by what isn't a lane: the loaded rows, grouped here.
const localGroup = computed((): Column | undefined => (v.value.group_by && !laneField.value ? columnOf(v.value.group_by, props.ctx.fields, issueRefs.value) : undefined));

const reorder = () => canReorder(v.value, props.ctx.dirty);
const movable = computed(() => props.ctx.canWrite && !localGroup.value && (reorder() || specs.value.length > 1));
const mover = useMover({
  lanes,
  across: "vertical",
  reorder,
  say: (m) => (props.ctx.say.status = m),
  async commit(it, from, to, index) {
    const body = moveWrite({
      view: v.value.number,
      field: laneField.value,
      from: specs.value[from]!,
      to: specs.value[to]!,
      after: afterFor(lanes.lanes[to]!.items.map((x) => x.id), it.id, index),
      reorder: reorder(),
    });
    if (!body) return;
    try {
      lanes.replace(await updateItem(props.ctx.at, it.id, body));
    } catch (e) {
      props.ctx.say.error = refusal(e);
      throw e;
    }
  },
});

const busy = reactive(new Set<string>());
async function set(it: ProjectItem, c: Column, raw: string) {
  busy.add(it.id);
  props.ctx.say.error = "";
  try {
    const fresh = await setCell(props.ctx.at, it, c, raw, props.ctx.issueDefs);
    // Set into another group's field: it belongs in that group now.
    if (laneField.value && c.kind === "field" && c.field.id === laneField.value.id) {
      const from = lanes.lanes.findIndex((l) => l.items.some((x) => x.id === it.id));
      const to = laneOf(fresh);
      if (from >= 0 && to >= 0 && from !== to) lanes.move(fresh, from, to, lanes.lanes[to]!.items.length);
    }
    lanes.replace(fresh);
  } catch (e) {
    props.ctx.say.error = refusal(e);
  } finally {
    busy.delete(it.id);
  }
}
/** An issue's editor's refusal, or "" as it tries again. */
const failed = (m: string) => (props.ctx.say.error = m);
/** The lane an item's value puts it in. */
function laneOf(it: ProjectItem): number {
  if (!laneField.value) return 0;
  const val = valueOf(it, laneField.value.id);
  const id = val?.single_select_option?.id ?? val?.iteration?.id ?? null;
  const k = specs.value.findIndex((s) => s.value === id);
  return k >= 0 ? k : 0;
}
function added(it: ProjectItem) {
  lanes.add(it, laneOf(it));
}
const rows = (k: number) => {
  const items = mover.shown(k);
  return localGroup.value ? groupBy(items, localGroup.value) : [{ name: "", items }];
};
defineExpose({ reload: lanes.reload, replace: lanes.replace, drop: lanes.drop, items: () => lanes.lanes.flatMap((l) => l.items) });
</script>

<template>
  <div class="table-wrap">
    <table class="grid">
      <thead>
        <tr>
          <th v-if="movable" class="handle-col"><span class="sr-only">Move</span></th>
          <th v-for="c in columns" :key="c.key" scope="col" :class="{ wide: c.key === 'title' }">{{ c.name }}</th>
        </tr>
      </thead>
      <tbody
        v-for="(lane, k) in lanes.lanes"
        :key="lane.key"
        :class="{ target: mover.held && mover.spot?.lane === k }"
        @dragover="mover.dragOver($event, k)"
        @drop="mover.drop($event)"
      >
        <tr v-if="laneField" class="group">
          <th :colspan="columns.length + (movable ? 1 : 0)" scope="rowgroup">
            <span class="group-name">{{ lane.name }}</span>
            <span class="counter" :aria-label="`${lane.total} items`">{{ lane.total }}</span>
            <span v-if="lane.dates" class="muted small">{{ lane.dates }}</span>
          </th>
        </tr>
        <tr v-if="lane.error">
          <td :colspan="columns.length + (movable ? 1 : 0)"><ErrorState :error="lane.error" /></td>
        </tr>
        <template v-for="g in rows(k)" :key="g.name">
          <tr v-if="localGroup" class="group">
            <th :colspan="columns.length" scope="rowgroup">
              <span class="group-name">{{ g.name || `No ${localGroup.name}` }}</span>
              <span v-if="!lane.next" class="counter" :aria-label="`${g.items.length} items`">{{ g.items.length }}</span>
            </th>
          </tr>
          <tr v-for="it in g.items" :key="it.id" :data-item="it.id" :class="{ held: mover.isHeld(it) }">
            <td v-if="movable" class="handle-col">
              <button
                type="button"
                class="handle"
                draggable="true"
                :data-grab="it.id"
                :aria-label="`Move ${itemTitle(it)}`"
                :aria-pressed="mover.isHeld(it) && mover.keys ? 'true' : 'false'"
                @keydown="mover.key($event, it, k)"
                @dragstart="mover.dragStart($event, it, k)"
                @dragend="mover.dragEnd()"
              >
                <Icon name="grabber" />
              </button>
            </td>
            <td v-for="c in columns" :key="c.key" :class="{ wide: c.key === 'title' }">
              <div class="title-cell">
                <ItemCell
                  :at="ctx.at"
                  :item="it"
                  :column="c"
                  :can-write="ctx.canWrite"
                  :closed="ctx.project.closed"
                  :busy="busy.has(it.id)"
                  :issue-defs="ctx.issueDefs"
                  @set="(raw) => set(it, c, raw)"
                  @open="emit('open', it)"
                  @changed="lanes.replace"
                  @gone="lanes.drop"
                  @failed="failed"
                />
                <button v-if="c.key === 'title'" type="button" class="btn btn-small icon-btn details" :aria-label="`Details of ${itemTitle(it)}`" @click="emit('open', it)">
                  <Icon name="kebab-horizontal" />
                </button>
              </div>
            </td>
          </tr>
        </template>
        <tr v-if="!lane.loading && !lane.items.length && !lane.error">
          <td :colspan="columns.length + (movable ? 1 : 0)" class="muted small empty">{{ laneField ? "None here." : ctx.filter ? "No items match." : "No items yet." }}</td>
        </tr>
        <tr v-if="lane.next || lane.loading">
          <td :colspan="columns.length + (movable ? 1 : 0)" class="more">
            <LoadMore :loading="lane.loading" :label="`Show more (${lane.items.length} of ${lane.total})`" @more="lanes.more(lane)" />
          </td>
        </tr>
        <tr v-if="ctx.canWrite">
          <td :colspan="columns.length + (movable ? 1 : 0)" class="add">
            <AddItem :id="`add-${lane.key}`" :at="ctx.at" :lane="lane" :field="laneField" @added="added" />
          </td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<style scoped>
.table-wrap {
  overflow-x: auto;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
}

.grid {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--font-size-ui-sm);
}

.grid th,
.grid td {
  padding: 4px 8px;
  border-bottom: var(--border-width) solid var(--color-border-subtle);
  text-align: left;
  vertical-align: middle;
  min-width: 8rem;
}

.grid thead th {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
  white-space: nowrap;
}

.grid .wide {
  min-width: 18rem;
}

.handle-col {
  width: 1%;
  min-width: 0 !important;
  padding: 0 2px !important;
}

.handle {
  display: inline-flex;
  padding: 4px 2px;
  border: 0;
  border-radius: var(--radius-default);
  background: none;
  color: var(--color-text-muted);
  cursor: grab;
}

.handle[aria-pressed="true"] {
  outline: 2px solid var(--color-accent-border);
  color: var(--color-text-strong);
}

.held {
  background: var(--color-surface-inset);
  opacity: 0.85;
}

.group th {
  padding-top: var(--space-3);
  background: var(--color-surface-box-header);
}

.group-name {
  margin-right: var(--space-2);
  font-weight: var(--font-weight-semibold);
}

tbody.target {
  outline: 2px dashed var(--color-border-input);
  outline-offset: -2px;
}

.title-cell {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  justify-content: space-between;
}

.details {
  visibility: hidden;
  padding: 0 6px;
}

tr:hover .details,
.details:focus-visible {
  visibility: visible;
}

.empty {
  padding: var(--space-3) var(--space-4);
}

.more,
.add {
  padding: 0 !important;
}
</style>
