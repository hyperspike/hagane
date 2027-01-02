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
// limits and hidden columns are the view's own. A hard limit (the
// server's to enforce) shows its column full at it, and a drop or an add
// there is refused here too; a refusal the server makes (a race) puts the
// card back and says why.
import { computed, ref } from "vue";
import type { IssueTypeColor, ProjectField, ProjectItem, ProjectView } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import { useLanes, type Lane } from "@/lib/lanes";
import { useMover } from "@/lib/mover";
import {
  applyEdit,
  boardFieldOf,
  columnKey,
  countLabel,
  editsOptions,
  fullReason,
  hardOf,
  limitOf,
  nameTaken,
  shownLanes,
  withHidden,
  withLimit,
  type ColumnEdit,
} from "@/lib/columns";
import { ApiError } from "@/lib/load";
import { COLOR_NAMES, COLORS } from "@/lib/planning";
import { listFields, refusal, updateField, updateItem, updateView } from "@/lib/projectCalls";
import type { ProjectCtx } from "@/lib/projectPage";
import { afterFor, canReorder, cellText, columnsOf, issueFieldsSeen, itemTitle, lanesOf, moveWrite, valueOf, type LaneSpec } from "@/lib/projects";
import AddItem from "./AddItem.vue";
import ColumnMenu from "./ColumnMenu.vue";
import ItemTitle from "./ItemTitle.vue";

const props = defineProps<{ ctx: ProjectCtx }>();
const emit = defineEmits<{ open: [it: ProjectItem]; field: [f: ProjectField]; view: [v: ProjectView] }>();
const v = computed(() => props.ctx.view);

/** The view's column field, else Status, else the first select or iteration field. */
const field = computed(() => boardFieldOf(props.ctx.fields, v.value.column_field));
// The columns shown: the field's, less those this view hides.
const specs = computed(() => (field.value ? shownLanes(lanesOf(field.value), v.value.hidden_columns ?? []) : []));
const hiddenCount = computed(() => (field.value ? lanesOf(field.value).length - specs.value.length : 0));
const lanes = useLanes(() =>
  field.value
    ? {
        at: props.ctx.at,
        view: props.ctx.dirty ? undefined : v.value.number,
        q: props.ctx.q,
  archived: props.ctx.archived,
        specs: specs.value,
        countsBy: field.value.id,
      }
    : undefined,
);
// What a card shows besides its title: the view's fields, but not the columns' own.
const shownOnCard = computed(() => {
  const refs = issueFieldsSeen(
    lanes.lanes.flatMap((l) => l.items),
    props.ctx.issueDefs,
  );
  return columnsOf(v.value.fields, props.ctx.fields, refs).filter((c) => !["title", "assignees", "labels", field.value?.id].includes(c.key));
});
const showLabels = computed(() => v.value.fields.includes("labels"));

// A column's limit in this view, and why it takes no more (a hard limit it is at).
const limits = computed(() => v.value.column_limits ?? []);
const countOf = (l: Lane) => countLabel(l.total, limitOf(limits.value, columnKey(l)), hardOf(limits.value, columnKey(l)));
const fullOf = (l: Lane | undefined) =>
  l ? fullReason(l.name, l.total, limitOf(limits.value, columnKey(l)), hardOf(limits.value, columnKey(l))) : undefined;

const reorder = () => canReorder(v.value, props.ctx.dirty);
const mover = useMover({
  lanes,
  across: "horizontal",
  reorder,
  say: (m) => (props.ctx.say.status = m),
  refuses: (_it, to) => fullOf(lanes.lanes[to]),
  async commit(it, from, to, index) {
    const body = moveWrite({
      view: v.value.number,
      field: field.value,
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

function laneOf(it: ProjectItem): number {
  if (!field.value) return 0;
  const val = valueOf(it, field.value.id);
  const id = val?.single_select_option?.id ?? val?.iteration?.id ?? null;
  const k = specs.value.findIndex((s) => s.value === id);
  return k >= 0 ? k : 0;
}
const added = (it: ProjectItem) => lanes.add(it, laneOf(it));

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
const setLimit = (l: LaneSpec, n: number | null, hard: boolean) =>
  saveView(
    { column_limits: withLimit(limits.value, columnKey(l), n, hard) },
    n ? `${l.name} is limited to ${n}${hard ? ", and refuses cards beyond it" : ""}.` : `${l.name} has no limit.`,
  );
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
    <div class="board" :aria-label="`Board by ${field.name}`" role="region">
      <section
        v-for="(lane, k) in lanes.lanes"
        :key="lane.key"
        class="column"
        :class="{
          target: mover.held && mover.spot?.lane === k,
          'drop-col': over === k && dragged !== k,
          dragging: dragged === k,
          refusing: !!mover.held && mover.held.from.lane !== k && !!fullOf(lane),
        }"
        :aria-labelledby="`col-${lane.key}`"
      >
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
          <span class="counter" :class="{ over: countOf(lane).over, full: countOf(lane).full }" :aria-label="countOf(lane).label">
            <Icon v-if="countOf(lane).full" name="lock" :size="12" />{{ countOf(lane).text }}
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
            :limit="limitOf(limits, columnKey(lane))"
            :hard="hardOf(limits, columnKey(lane))"
            :count="lane.total"
            :can-left="optionIndexOf(lane) > 0"
            :can-right="optionIndexOf(lane) >= 0 && optionIndexOf(lane) < options.length - 1"
            :last="options.length <= 1"
            :busy="busy"
            :taken="(n: string) => nameTaken(options, n, lane.value ?? undefined)"
            @close="menu = null"
            @change="(c) => change(lane, c)"
            @limit="(n, hard) => setLimit(lane, n, hard)"
            @hide="hide(lane)"
            @move="(by) => shift(lane, by)"
            @remove="remove(lane)"
          />
        </header>
        <p v-if="lane.description || lane.dates" class="column-note small muted">{{ lane.description || lane.dates }}</p>
        <ErrorState v-if="lane.error" :error="lane.error" />
        <ul class="cards" @dragover="mover.dragOver($event, k)" @drop="mover.drop($event)">
          <li
            v-for="it in mover.shown(k)"
            :key="it.id"
            class="card"
            :class="{ held: mover.isHeld(it) }"
            :data-item="it.id"
            :draggable="ctx.canWrite ? 'true' : undefined"
            @dragstart="mover.dragStart($event, it, k)"
            @dragend="mover.dragEnd()"
          >
            <div class="card-top">
              <span v-if="it.content" class="where muted small">{{ it.content.repository.name }} #{{ it.content.number }}</span>
              <span v-else class="where muted small">Draft</span>
              <button
                v-if="ctx.canWrite"
                type="button"
                class="handle"
                :data-grab="it.id"
                :aria-label="`Move ${itemTitle(it)}`"
                :aria-pressed="mover.isHeld(it) && mover.keys ? 'true' : 'false'"
                @keydown="mover.key($event, it, k)"
              >
                <Icon name="grabber" />
              </button>
              <button type="button" class="handle" :aria-label="`Details of ${itemTitle(it)}`" @click="emit('open', it)"><Icon name="kebab-horizontal" /></button>
            </div>
            <ItemTitle :item="it" @open="emit('open', it)" />
            <div v-if="showLabels && it.content?.labels.length" class="chips">
              <LabelChip v-for="l in it.content.labels" :key="l.id" :name="l.name" :color="l.color" />
            </div>
            <dl v-if="shownOnCard.some((c) => cellText(it, c))" class="values small">
              <template v-for="c in shownOnCard" :key="c.key">
                <div v-if="cellText(it, c)">
                  <dt class="muted">{{ c.name }}</dt>
                  <dd>{{ cellText(it, c) }}</dd>
                </div>
              </template>
            </dl>
            <span v-if="it.content?.assignees.length" class="assignees">
              <Avatar v-for="a in it.content.assignees" :key="a.login" :name="a.login" :src="a.avatar_url" :size="20" :title="a.login" />
            </span>
          </li>
        </ul>
        <button v-if="lane.next" type="button" class="btn btn-small more" :disabled="lane.loading" @click="lanes.more(lane)">
          {{ lane.loading ? "Loading…" : `Show more (${lane.items.length} of ${lane.total})` }}
        </button>
        <AddItem v-if="ctx.canWrite && !fullOf(lane)" :id="`add-${lane.key}`" :at="ctx.at" :lane="lane" :field="field" @added="added" />
        <p v-else-if="ctx.canWrite" class="full-note small muted">{{ fullOf(lane) }}</p>
      </section>
      <section v-if="canEdit && editsOptions(field)" class="column add-column" aria-label="Add a column">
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

.column.refusing {
  border-style: dashed;
  opacity: 0.7;
}

.full-note {
  margin: 0;
  padding: var(--space-1) var(--space-3) var(--space-2);
}

.counter.over {
  background: color-mix(in oklch, var(--color-attention-text) 16%, transparent);
  color: var(--color-attention-text);
  font-weight: var(--font-weight-semibold);
  box-shadow: inset 0 0 0 1px var(--color-attention-text);
}

/* Full at a hard limit: after over, so a column past one reads as full. */
.counter.full {
  display: inline-flex;
  align-items: center;
  gap: 2px;
  background: color-mix(in oklch, var(--color-danger-text) 14%, transparent);
  color: var(--color-danger-text);
  font-weight: var(--font-weight-semibold);
  box-shadow: inset 0 0 0 1px var(--color-danger-text);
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

.card {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  padding: var(--space-2);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
  font-size: var(--font-size-ui-sm);
}

.card[draggable="true"] {
  cursor: grab;
}

.card.held {
  border-style: dashed;
  border-color: var(--color-accent-border);
  opacity: 0.85;
}

.card-top {
  display: flex;
  align-items: center;
  gap: var(--space-1);
}

.where {
  flex: 1;
  min-width: 0;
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

.handle[aria-pressed="true"] {
  outline: 2px solid var(--color-accent-border);
  color: var(--color-text-strong);
}

.chips {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
}

.values {
  margin: 0;
  display: flex;
  flex-wrap: wrap;
  gap: 2px var(--space-3);
}

.values div {
  display: flex;
  gap: 4px;
}

.values dd {
  margin: 0;
}

.assignees {
  display: flex;
  gap: 2px;
}

.more {
  margin: 0 var(--space-2);
}
</style>
