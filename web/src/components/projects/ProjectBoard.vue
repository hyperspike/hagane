<script setup lang="ts">
// A project's board layout: a column an option of a select field, or an
// iteration, "No <field>" first. Each column pages on its own query, and
// one counts_by call counts them all: a reader sees, and counts, only the
// items they can read. A card moves by dragging, or by its handle with Space and the
// arrow keys; either way the drop is one write, of the column's value and
// the card's place in the view's order.
import { computed } from "vue";
import type { ProjectItem } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LabelChip from "@/components/LabelChip.vue";
import { useLanes } from "@/lib/lanes";
import { useMover } from "@/lib/mover";
import { COLORS } from "@/lib/planning";
import { refusal, updateItem } from "@/lib/projectCalls";
import type { ProjectCtx } from "@/lib/projectPage";
import { afterFor, canReorder, cellText, columnsOf, issueFieldsSeen, itemTitle, laneFields, lanesOf, moveWrite, valueOf } from "@/lib/projects";
import AddItem from "./AddItem.vue";
import ItemTitle from "./ItemTitle.vue";

const props = defineProps<{ ctx: ProjectCtx }>();
const emit = defineEmits<{ open: [it: ProjectItem] }>();
const v = computed(() => props.ctx.view);

/** The view's column field, else Status, else the first select or iteration field. */
const field = computed(() => {
  const fs = laneFields(props.ctx.fields);
  return fs.find((f) => f.id === v.value.column_field) ?? fs.find((f) => f.name === "Status") ?? fs[0];
});
const specs = computed(() => (field.value ? lanesOf(field.value) : []));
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

const reorder = () => canReorder(v.value, props.ctx.dirty);
const mover = useMover({
  lanes,
  across: "horizontal",
  reorder,
  say: (m) => (props.ctx.say.status = m),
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
defineExpose({ reload: lanes.reload, replace: lanes.replace, drop: lanes.drop, items: () => lanes.lanes.flatMap((l) => l.items) });
</script>

<template>
  <p v-if="!field" class="box box-empty">A board's columns are a single select or iteration field's, and this project has neither. Add one in its fields.</p>
  <template v-else>
    <p v-if="ctx.canWrite && !reorder()" class="small muted">
      {{ ctx.dirty ? "Save the filter to change the order of cards." : "This view is sorted, so cards move between columns but keep the sort's order." }}
    </p>
    <div class="board" :aria-label="`Board by ${field.name}`" role="region">
      <section
        v-for="(lane, k) in lanes.lanes"
        :key="lane.key"
        class="column"
        :class="{ target: mover.held && mover.spot?.lane === k }"
        :aria-labelledby="`col-${lane.key}`"
      >
        <header class="column-head">
          <span v-if="lane.color" class="dot" :style="{ background: COLORS[lane.color as keyof typeof COLORS] }" aria-hidden="true" />
          <h2 :id="`col-${lane.key}`" class="column-name">{{ lane.name }}</h2>
          <span class="counter" :aria-label="`${lane.total} items`">{{ lane.total }}</span>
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
        <AddItem v-if="ctx.canWrite" :id="`add-${lane.key}`" :at="ctx.at" :lane="lane" :field="field" @added="added" />
      </section>
    </div>
  </template>
</template>

<style scoped>
.board {
  display: flex;
  gap: var(--space-3);
  align-items: flex-start;
  overflow-x: auto;
  padding-bottom: var(--space-2);
}

.column {
  flex: 0 0 300px;
  display: flex;
  flex-direction: column;
  max-height: calc(100vh - 220px);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

.column.target {
  border-color: var(--color-accent-border);
}

.column-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-2) var(--space-3) 0;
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
  width: 12px;
  height: 12px;
  border-radius: 50%;
}

.cards {
  flex: 1;
  min-height: 3rem;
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
