<script setup lang="ts">
// A project's board layout: a column an option of a select field, or an
// iteration, "No <field>" first. Each column pages on its own query, and
// one counts_by call counts them all: a reader sees, and counts, only the
// items they can read. A card moves by dragging, or by its handle with Space and the
// arrow keys; either way the drop is one write, of the column's value and
// the card's place in the view's order.
//
// Those who may write edit the columns here (PL8): a "+" column adds an
// option, each header's menu renames, recolours, describes, moves, limits,
// hides and deletes, and a header drags to reorder. Every change to the
// options is one updateProjectField with the whole list (ids kept);
// limits and hidden columns are the view's own.
//
// With the view's group_by the board has swimlanes, as GitHub's does: a
// row a value of that field, each with the board's columns, folding away
// (boardGrid.ts lists and counts them). A card moved to another lane gets
// the lane's value in the same write; a lane of the issue's own (its
// assignees, say) refuses it. A column's count and limit are across
// every lane.
import { computed, ref } from "vue";
import type { IssueTypeColor, ProjectField, ProjectItem, ProjectView } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import { useBoardGrid } from "@/lib/boardGrid";
import { useMover } from "@/lib/mover";
import { applyEdit, boardFieldOf, columnKey, countLabel, editsOptions, limitOf, nameTaken, shownLanes, withHidden, withLimit, type ColumnEdit } from "@/lib/columns";
import { ApiError } from "@/lib/load";
import { COLOR_NAMES, COLORS } from "@/lib/planning";
import { listFields, refusal, updateField, updateItem, updateView } from "@/lib/projectCalls";
import type { ProjectCtx } from "@/lib/projectPage";
import { canReorder, columnsOf, issueFieldsSeen, lanesOf, moveWrite, type LaneSpec } from "@/lib/projects";
import { cellAt, cellIndex, gridStep, groupingOf, laneRefusal, laneSet, withLane } from "@/lib/swimlanes";
import AddItem from "./AddItem.vue";
import BoardCard from "./BoardCard.vue";
import ColumnMenu from "./ColumnMenu.vue";
import SwimlaneHead from "./SwimlaneHead.vue";

const props = defineProps<{ ctx: ProjectCtx }>();
const emit = defineEmits<{ open: [it: ProjectItem]; field: [f: ProjectField]; view: [v: ProjectView] }>();
const v = computed(() => props.ctx.view);

/** The view's column field, else Status, else the first select or iteration field. */
const field = computed(() => boardFieldOf(props.ctx.fields, v.value.column_field));
// The columns shown: the field's, less those this view hides.
const specs = computed(() => (field.value ? shownLanes(lanesOf(field.value), v.value.hidden_columns ?? []) : []));
const hiddenCount = computed(() => (field.value ? lanesOf(field.value).length - specs.value.length : 0));
// The swimlanes, if the view has them; never of the columns' own field.
const grouping = computed(() => groupingOf(v.value.group_by, props.ctx.fields, props.ctx.issueDefs, field.value?.id));
// The cells, lane by lane; without swimlanes, a cell is a column.
const lanes = useBoardGrid(() =>
  field.value
    ? {
        at: props.ctx.at,
        view: props.ctx.dirty ? undefined : v.value.number,
        q: props.ctx.q,
        archived: props.ctx.archived,
        columns: specs.value,
        field: field.value,
        grouping: grouping.value,
      }
    : undefined,
);
const cols = computed(() => specs.value.length);
const rowOf = (k: number) => cellAt(k, cols.value).row;
const cell = (r: number, c: number) => cellIndex(r, c, cols.value);
// Folded lanes, by key: the person's own, for as long as the page is open.
const folded = ref(new Set<string>());
const isFolded = (r: number) => folded.value.has(lanes.rows[r]?.key ?? "");
function fold(r: number) {
  const key = lanes.rows[r]?.key ?? "";
  const next = new Set(folded.value);
  if (!next.delete(key)) next.add(key);
  folded.value = next;
}
// With swimlanes: a column a column of the grid (and the "+" column after
// them), then a lane's header and its cells, lane by lane, then a row for
// columns that page as one.
const gridStyle = computed(() =>
  lanes.grouped
    ? {
        gridTemplateColumns: `repeat(${cols.value}, 320px)${canEdit.value && editsOptions(field.value) ? " 240px" : ""}`,
        gridTemplateRows: `auto repeat(${lanes.rows.length}, auto auto) auto`,
      }
    : undefined,
);
// What a card added to a cell gets besides its column's value: its lane's.
const alsoSets = (r: number) => {
  const row = lanes.rows[r];
  const set = row && row.value !== null ? laneSet(grouping.value, row) : undefined;
  return set ? [set] : undefined;
};
// Moving to another lane of the issue's own: refused, and said why.
const laneMoveRefusal = (from: number, to: number) => (rowOf(from) !== rowOf(to) ? laneRefusal(grouping.value) : "");
// What a card shows besides its title: the view's fields, but not the columns' own.
const shownOnCard = computed(() => {
  const refs = issueFieldsSeen(
    lanes.lanes.flatMap((l) => l.items),
    props.ctx.issueDefs,
  );
  return columnsOf(v.value.fields, props.ctx.fields, refs).filter((c) => !["title", "assignees", "labels", field.value?.id, grouping.value ? v.value.group_by : undefined].includes(c.key));
});
const showLabels = computed(() => v.value.fields.includes("labels"));

const reorder = () => canReorder(v.value, props.ctx.dirty);
const mover = useMover({
  lanes,
  across: "horizontal",
  reorder,
  say: (m) => (props.ctx.say.status = m),
  step: (spot, key, sizes) => gridStep(spot, key, sizes, cols.value, (r) => !isFolded(r)),
  refusal: laneMoveRefusal,
  async commit(it, from, to) {
    const a = cellAt(from, cols.value);
    const b = cellAt(to, cols.value);
    const body = withLane(
      moveWrite({
        view: v.value.number,
        field: field.value,
        from: specs.value[a.col]!,
        to: specs.value[b.col]!,
        after: lanes.afterIn(to, it.id),
        reorder: reorder(),
      }),
      a.row !== b.row ? laneSet(grouping.value, lanes.rows[b.row]!) : undefined,
    );
    if (!body) return;
    try {
      lanes.replace(await updateItem(props.ctx.at, it.id, body));
    } catch (e) {
      props.ctx.say.error = refusal(e);
      throw e;
    }
  },
});

const added = (it: ProjectItem) => lanes.add(it, lanes.cellOf(it));

// ---- editing the columns --------------------------------------------------

const canEdit = computed(() => props.ctx.canWrite);
const options = computed(() => field.value?.options ?? []);
const isOption = (l: LaneSpec) => editsOptions(field.value) && l.value !== null;
const optionIndexOf = (l: LaneSpec) => options.value.findIndex((o) => o.id === l.value);
const busy = ref(false);
const menu = ref<string | null>(null);

// One change to the options: sent with the field's updated_at as read, so
// a list read before another's change is refused (409) rather than undoing
// it. Then the field is read again and the change made on that, if it
// still fits; else the board shows the field as it is now, and says so.
async function saveOptions(edit: ColumnEdit, said: string) {
  const start = field.value;
  if (!start) return;
  let f: ProjectField = start;
  busy.value = true;
  try {
    for (let tries = 0; ; tries++) {
      const list = applyEdit(f.options, edit);
      if (!list) {
        emit("field", f);
        menu.value = null;
        props.ctx.say.error = `${f.name} was changed meanwhile, and that change no longer fits it: the board shows it as it is now.`;
        return;
      }
      try {
        emit("field", await updateField(props.ctx.at, f.id, { options: list, expected_version: f.version }));
        break;
      } catch (e) {
        if (tries > 0 || !(e instanceof ApiError && e.status === 409 && e.problem?.code === "field_changed")) throw e;
        const id = f.id;
        const fresh = (await listFields(props.ctx.at)).find((x) => x.id === id);
        if (!fresh) throw e;
        f = fresh;
      }
    }
    menu.value = null;
    props.ctx.say.status = said;
  } catch (e) {
    props.ctx.say.error = refusal(e);
  } finally {
    busy.value = false;
  }
}
async function saveView(body: { column_limits?: typeof v.value.column_limits; hidden_columns?: string[] }, said: string) {
  busy.value = true;
  try {
    emit("view", await updateView(props.ctx.at, v.value.number, body));
    menu.value = null;
    props.ctx.say.status = said;
  } catch (e) {
    props.ctx.say.error = refusal(e);
  } finally {
    busy.value = false;
  }
}
const change = (l: LaneSpec, c: { name: string; color: IssueTypeColor; description: string }) =>
  saveOptions({ kind: "change", id: l.value!, ...c }, `Saved the ${c.name} column.`);
const setLimit = (l: LaneSpec, n: number | null) =>
  saveView({ column_limits: withLimit(v.value.column_limits ?? [], columnKey(l), n) }, n ? `${l.name} is limited to ${n}.` : `${l.name} has no limit.`);
const hide = (l: LaneSpec) => saveView({ hidden_columns: withHidden(v.value.hidden_columns ?? [], columnKey(l), true) }, `${l.name} is hidden from this view.`);
const remove = (l: LaneSpec) => saveOptions({ kind: "remove", id: l.value! }, `Deleted ${l.name}.`);
function shift(l: LaneSpec, by: -1 | 1) {
  if (optionIndexOf(l) < 0) return;
  void saveOptions({ kind: "shift", id: l.value!, by }, `Moved ${l.name} ${by < 0 ? "left" : "right"}.`);
}

// The "+" column: a new option at the end.
const adding = ref(false);
const newName = ref("");
const newColor = ref<IssueTypeColor>("gray");
async function addColumn() {
  const n = newName.value.trim();
  if (!n || nameTaken(options.value, n)) return;
  await saveOptions({ kind: "add", name: n, color: newColor.value }, `Added the ${n} column.`);
  if (!props.ctx.say.error) {
    adding.value = false;
    newName.value = "";
    newColor.value = "gray";
  }
}

// Dragging a header: it takes the place of the header it is dropped on.
// "No <field>" doesn't move, and nothing drops on it.
const dragged = ref<number | null>(null);
const over = ref<number | null>(null);
function headStart(e: DragEvent, k: number) {
  const l = specs.value[k]!;
  if (!canEdit.value || !isOption(l) || busy.value) return;
  dragged.value = k;
  if (e.dataTransfer) {
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", l.name);
  }
}
function headOver(e: DragEvent, k: number) {
  if (dragged.value === null || !isOption(specs.value[k]!)) return;
  e.preventDefault();
  over.value = k;
}
function headDrop(e: DragEvent, k: number) {
  const from = dragged.value;
  dragged.value = over.value = null;
  if (from === null || from === k || !isOption(specs.value[k]!)) return;
  e.preventDefault();
  const l = specs.value[from]!;
  void saveOptions({ kind: "move", id: l.value!, to: specs.value[k]!.value! }, `Moved ${l.name} to where ${specs.value[k]!.name} was.`);
}
const headEnd = () => (dragged.value = over.value = null);
defineExpose({ reload: lanes.reload, replace: lanes.replace, drop: lanes.drop, items: () => lanes.lanes.flatMap((l) => l.items) });
</script>

<template>
  <p v-if="!field" class="box box-empty">A board's columns are a single select or iteration field's, and this project has neither. Add one in its fields.</p>
  <template v-else>
    <p v-if="ctx.canWrite && !reorder()" class="small muted">
      {{ ctx.dirty ? "Save the filter to change the order of cards." : "This view is sorted, so cards move between columns but keep the sort's order." }}
    </p>
    <p v-if="hiddenCount" class="small muted">
      {{ hiddenCount === 1 ? "1 column is" : `${hiddenCount} columns are` }} hidden from this view: the view's settings show {{ hiddenCount === 1 ? "it" : "them" }} again.
    </p>
    <p v-if="ctx.canWrite && laneRefusal(grouping)" class="small muted">Cards move between columns here, not between lanes: {{ laneRefusal(grouping) }}</p>
    <div
      class="board"
      :class="{ grouped: lanes.grouped }"
      :style="gridStyle"
      :aria-label="grouping ? `Board by ${field.name}, in swimlanes by ${grouping.name}` : `Board by ${field.name}`"
      role="region"
    >
      <section
        v-for="(lane, k) in specs"
        :key="lane.key"
        class="column"
        :class="{ target: mover.held && mover.spot && cellAt(mover.spot.lane, cols).col === k, 'drop-col': over === k && dragged !== k, dragging: dragged === k }"
        :style="lanes.grouped ? { gridColumn: k + 1 } : undefined"
        :aria-labelledby="`col-${lane.key}`"
      >
        <div class="column-top">
          <header
            class="column-head"
            :class="{ movable: canEdit && isOption(lane) }"
            :draggable="canEdit && isOption(lane) ? 'true' : undefined"
            @dragstart="headStart($event, k)"
            @dragover="headOver($event, k)"
            @drop="headDrop($event, k)"
            @dragend="headEnd"
          >
            <span v-if="lane.color" class="dot" :style="{ background: COLORS[lane.color as keyof typeof COLORS] }" aria-hidden="true" />
            <h2 :id="`col-${lane.key}`" class="column-name">{{ lane.name }}</h2>
            <span
              class="counter"
              :class="{ over: countLabel(lanes.columnTotal(k), limitOf(v.column_limits ?? [], columnKey(lane))).over }"
              :aria-label="countLabel(lanes.columnTotal(k), limitOf(v.column_limits ?? [], columnKey(lane))).label"
            >
              {{ countLabel(lanes.columnTotal(k), limitOf(v.column_limits ?? [], columnKey(lane))).text }}
            </span>
            <button
              v-if="canEdit"
              type="button"
              class="handle"
              :aria-label="`Edit the ${lane.name} column`"
              :aria-expanded="menu === lane.key"
              aria-haspopup="dialog"
              @click="menu = menu === lane.key ? null : lane.key"
            >
              <Icon name="kebab-horizontal" />
            </button>
            <ColumnMenu
              v-if="menu === lane.key && field"
              :at="ctx.at"
              :name="lane.name"
              :field-name="field.name"
              :color="lane.color"
              :description="lane.description"
              :option="isOption(lane)"
              :iteration="field.data_type === 'iteration' && lane.value !== null"
              :limit="limitOf(v.column_limits ?? [], columnKey(lane))"
              :count="lanes.columnTotal(k)"
              :can-left="optionIndexOf(lane) > 0"
              :can-right="optionIndexOf(lane) >= 0 && optionIndexOf(lane) < options.length - 1"
              :last="options.length <= 1"
              :busy="busy"
              :taken="(n: string) => nameTaken(options, n, lane.value ?? undefined)"
              @close="menu = null"
              @change="(c) => change(lane, c)"
              @limit="(n) => setLimit(lane, n)"
              @hide="hide(lane)"
              @move="(by) => shift(lane, by)"
              @remove="remove(lane)"
            />
          </header>
          <p v-if="lane.description || lane.dates" class="column-note small muted">{{ lane.description || lane.dates }}</p>
        </div>
        <template v-for="(row, r) in lanes.rows" :key="row.key">
          <div v-if="lanes.grouped" class="lane-gap" :style="{ gridRow: 2 + 2 * r }" aria-hidden="true" />
          <div
            v-if="!isFolded(r) && lanes.lanes[cell(r, k)]"
            :id="lanes.grouped ? `cell-${row.key}-${lane.key}` : undefined"
            class="cell"
            :class="{ target: lanes.grouped && mover.held && mover.spot?.lane === cell(r, k), refuse: mover.held && mover.refuses(cell(r, k)) }"
            :style="lanes.grouped ? { gridRow: 3 + 2 * r } : undefined"
            :role="lanes.grouped ? 'group' : undefined"
            :aria-label="lanes.grouped ? lanes.lanes[cell(r, k)]!.name : undefined"
          >
            <ErrorState v-if="lanes.lanes[cell(r, k)]!.error" :error="lanes.lanes[cell(r, k)]!.error!" />
            <ul class="cards" @dragover="mover.dragOver($event, cell(r, k))" @drop="mover.drop($event)">
              <BoardCard
                v-for="it in mover.shown(cell(r, k))"
                :key="it.id"
                :item="it"
                :can-write="ctx.canWrite"
                :held="mover.isHeld(it)"
                :keys="mover.keys"
                :shown="shownOnCard"
                :show-labels="showLabels"
                @dragstart="mover.dragStart($event, it, cell(r, k))"
                @dragend="mover.dragEnd()"
                @grab="(e) => mover.key(e, it, cell(r, k))"
                @open="emit('open', it)"
              />
            </ul>
            <button v-if="lanes.lanes[cell(r, k)]!.next" type="button" class="btn btn-small more" :disabled="lanes.lanes[cell(r, k)]!.loading" @click="lanes.more(lanes.lanes[cell(r, k)]!)">
              {{ lanes.lanes[cell(r, k)]!.loading ? "Loading…" : `Show more (${lanes.lanes[cell(r, k)]!.items.length} of ${lanes.lanes[cell(r, k)]!.total})` }}
            </button>
            <AddItem v-if="ctx.canWrite" :id="`add-${lanes.lanes[cell(r, k)]!.key}`" :at="ctx.at" :lane="lanes.lanes[cell(r, k)]!" :field="field" :also="alsoSets(r)" @added="added" />
          </div>
        </template>
        <div v-if="lanes.columnMore(k)" class="column-foot" :style="lanes.grouped ? { gridRow: 2 + 2 * lanes.rows.length } : undefined">
          <button type="button" class="btn btn-small more" :disabled="lanes.columnMore(k)!.loading" @click="lanes.more(lanes.columnMore(k)!)">
            {{ lanes.columnMore(k)!.loading ? "Loading…" : `Show more of ${lane.name} (${lanes.columnMore(k)!.items.length} of ${lanes.columnMore(k)!.total})` }}
          </button>
        </div>
      </section>
      <template v-if="lanes.grouped">
        <SwimlaneHead
          v-for="(row, r) in lanes.rows"
          :id="`lane-${row.key}`"
          :key="row.key"
          class="lane"
          :style="{ gridRow: 2 + 2 * r }"
          :name="row.name"
          :total="row.total"
          :folded="isFolded(r)"
          :color="row.color ? COLORS[row.color as keyof typeof COLORS] : undefined"
          :note="row.dates"
          @toggle="fold(r)"
        />
      </template>
      <section v-if="canEdit && editsOptions(field)" class="column add-column" :style="lanes.grouped ? { gridColumn: cols + 1, gridRow: '1 / -1' } : undefined" aria-label="Add a column">
        <button v-if="!adding" type="button" class="btn add-btn" :disabled="options.length >= 50" :title="options.length >= 50 ? 'A field has at most 50 options' : undefined" @click="adding = true">
          <Icon name="plus" />Add a column
        </button>
        <form v-else class="add-form" @submit.prevent="addColumn" @keydown.esc="adding = false">
          <label for="board-new-col" class="small">A new {{ field.name }} option</label>
          <input id="board-new-col" v-model="newName" class="input input-small" maxlength="50" placeholder="Name" required autofocus />
          <span v-if="newName.trim() && nameTaken(options, newName)" class="small text-danger">{{ field.name }} has an option of that name.</span>
          <label for="board-new-color" class="small">Colour</label>
          <span class="field-row">
            <span class="dot" :style="{ background: COLORS[newColor] }" aria-hidden="true" />
            <select id="board-new-color" v-model="newColor" class="input input-small">
              <option v-for="c in COLOR_NAMES" :key="c" :value="c">{{ c }}</option>
            </select>
          </span>
          <span class="field-row">
            <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !newName.trim() || nameTaken(options, newName)">Add</button>
            <button type="button" class="btn btn-small" @click="adding = false">Cancel</button>
          </span>
        </form>
      </section>
    </div>
  </template>
</template>

<style scoped>
/* Columns of one width side by side, scrolling across; each as tall as
   the board, its header fixed and its cards scrolling down. */
.board {
  display: flex;
  gap: var(--space-3);
  align-items: stretch;
  overflow-x: auto;
  height: max(420px, calc(100vh - 310px));
  padding-bottom: var(--space-2);
}

.column {
  position: relative;
  flex: 0 0 320px;
  display: flex;
  flex-direction: column;
  min-height: 0;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

.column.target,
.column.drop-col {
  border-color: var(--color-accent-border);
}

.column.dragging {
  opacity: 0.6;
}

.column-top {
  flex: none;
}

.column-head {
  position: relative;
  flex: none;
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-2) var(--space-2) var(--space-1) var(--space-3);
}

.column-head.movable {
  cursor: grab;
}

.counter.over {
  background: color-mix(in oklch, var(--color-attention-text) 16%, transparent);
  color: var(--color-attention-text);
  font-weight: var(--font-weight-semibold);
  box-shadow: inset 0 0 0 1px var(--color-attention-text);
}

.add-column {
  flex: 0 0 240px;
  border-style: dashed;
  background: none;
  padding: var(--space-2);
}

.add-btn {
  width: 100%;
  justify-content: center;
}

.add-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.column-name {
  flex: 1;
  margin: 0;
  font-size: var(--font-size-ui-sm);
  font-weight: var(--font-weight-semibold);
}

.column-note {
  margin: 0;
  padding: 0 var(--space-3);
}

.dot {
  flex: none;
  width: 12px;
  height: 12px;
  border-radius: 50%;
}

.cards {
  flex: 1;
  min-height: 3rem;
  overscroll-behavior: contain;
  margin: 0;
  padding: var(--space-2);
  list-style: none;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.handle {
  display: inline-flex;
  padding: 2px;
  border: 0;
  border-radius: var(--radius-default);
  background: none;
  color: var(--color-text-muted);
  cursor: pointer;
}

/* A cell: without swimlanes the whole column under its header, its cards
   scrolling down. */
.cell {
  flex: 1;
  display: flex;
  flex-direction: column;
  min-height: 0;
}

/* With swimlanes the board is a grid: the column headers on top, then a
   lane's header across every column and a row of its cells, lane by
   lane. A column spans every row (a subgrid), so it stays one strip with
   its limit; the board scrolls both ways, the headers held at the top. */
.board.grouped {
  display: grid;
  grid-auto-columns: 320px;
  column-gap: var(--space-3);
  align-items: stretch;
  overflow: auto;
  height: auto;
  max-height: max(420px, calc(100vh - 310px));
}

.grouped .column {
  display: grid;
  grid-row: 1 / -1;
  grid-template-rows: subgrid;
}

.grouped .column-top {
  position: sticky;
  top: 0;
  z-index: 2;
  grid-row: 1;
  border-radius: var(--radius-default) var(--radius-default) 0 0;
  background: var(--color-surface-inset);
}

.grouped .cell {
  border-bottom: var(--border-width) dashed var(--color-border-subtle);
}

.grouped .cards {
  overflow-y: visible;
}

.grouped .cell.target {
  outline: 2px dashed var(--color-accent-border);
  outline-offset: -2px;
}

.cell.refuse {
  outline: 2px dashed var(--color-danger-border, var(--color-border-input));
  outline-offset: -2px;
  opacity: 0.7;
}

.lane-gap {
  min-height: 2.25rem;
}

/* A lane's header lies across the columns; its name stays in sight as the
   board scrolls across. */
.lane {
  position: relative;
  z-index: 1;
  grid-column: 1 / -1;
  align-self: center;
  border-top: var(--border-width) solid var(--color-border-default);
  border-bottom: var(--border-width) solid var(--color-border-default);
  background: var(--color-surface-box-header);
}

.lane :deep(.fold) {
  position: sticky;
  left: var(--space-2);
}

.column-foot {
  padding: var(--space-2) 0;
}

.more {
  margin: 0 var(--space-2);
}
</style>
