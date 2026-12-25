<script setup lang="ts">
// A project's roadmap layout: each item a bar across the days from its
// start date to its target date, or across its iteration. The dates are
// the view's: the first two date fields it shows, else its iteration
// field (projects.ts, roadmapSource). Dragging a bar moves it; dragging
// an end moves that end. With a keyboard, Space picks a bar up, the arrow
// keys move it a day (Shift and an arrow moves its end), and Space drops
// it. An iteration's bar moves from one iteration to the next. A drop is
// one write.
import { computed, reactive, ref } from "vue";
import type { ProjectItem, ProjectIteration } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import LoadMore from "@/components/LoadMore.vue";
import { useLanes } from "@/lib/lanes";
import { refusal, setValue } from "@/lib/projectCalls";
import { setDates, type ProjectCtx } from "@/lib/projectPage";
import {
  ALL_LANE,
  byStart,
  dateOf,
  dateValue,
  dayNumber,
  dragged,
  issueFieldsSeen,
  iterationAt,
  iterationDates,
  iterationLast,
  itemTitle,
  roadmapRange,
  roadmapSource,
  shortDate,
  spanOf,
  today,
  type DragMode,
} from "@/lib/projects";
import ItemTitle from "./ItemTitle.vue";
import ValueEditor from "./ValueEditor.vue";

type Span = { start: string; end: string };
const props = defineProps<{ ctx: ProjectCtx }>();
const emit = defineEmits<{ open: [it: ProjectItem] }>();
const v = computed(() => props.ctx.view);

const lanes = useLanes(() => ({
  at: props.ctx.at,
  view: props.ctx.dirty ? undefined : v.value.number,
  q: props.ctx.q,
  archived: props.ctx.archived,
  specs: [ALL_LANE],
}));
const lane = computed(() => lanes.lanes[0]);
const items = computed(() => lane.value?.items ?? []);
const refs = computed(() => issueFieldsSeen(items.value, props.ctx.issueDefs));
const src = computed(() => roadmapSource(v.value.fields, props.ctx.fields, refs.value));
const iterations = computed((): ProjectIteration[] => {
  const s = src.value;
  if (s.kind !== "iteration") return [];
  const c = s.field.configuration;
  return byStart([...(c?.completed_iterations ?? []), ...(c?.iterations ?? [])]);
});

const ZOOM = { month: 24, quarter: 8, year: 3 } as const;
const zoom = ref<keyof typeof ZOOM>("month");
const dayW = computed(() => ZOOM[zoom.value]);
const on = today();

// The bar being moved, and where it is now.
const moving = reactive({ id: "", span: null as Span | null, keys: false });
const spanShown = (it: ProjectItem) => (moving.id === it.id && moving.span ? moving.span : spanOf(it, src.value));
const range = computed(() =>
  roadmapRange(
    items.value.map((it) => spanShown(it)).filter((s): s is Span => !!s),
    on,
  ),
);
const width = computed(() => range.value.days * dayW.value);
const x = (d: string) => (dayNumber(d) - range.value.first) * dayW.value;
const barStyle = (s: Span) => ({ left: `${x(s.start)}px`, width: `${Math.max(1, dayNumber(s.end) - dayNumber(s.start) + 1) * dayW.value}px` });

// The scale: a mark at each month's first day, and the iterations, if any.
const months = computed(() => {
  const out: { left: number; label: string }[] = [];
  for (let n = range.value.first; n < range.value.first + range.value.days; n++) {
    const d = dateOf(n);
    if (d.endsWith("-01") || n === range.value.first) out.push({ left: (n - range.value.first) * dayW.value, label: `${shortDate(d).split(" ")[0]} ${d.slice(0, 4)}` });
  }
  return out;
});
const weeks = computed(() => {
  const out: number[] = [];
  for (let n = range.value.first; n < range.value.first + range.value.days; n += 7) out.push((n - range.value.first) * dayW.value);
  return out;
});

// ---- writes ----

const busy = ref("");
async function write(it: ProjectItem, to: Span) {
  const s = src.value;
  const was = spanOf(it, s);
  busy.value = it.id;
  props.ctx.say.error = "";
  try {
    if (s.kind === "iteration") {
      const target = iterationAt(iterations.value, to.start);
      if (!target) throw new Error("There is no iteration there.");
      lanes.replace(await setValue(props.ctx.at, it.id, s.field.id, target.id));
      props.ctx.say.status = `${itemTitle(it)} is in ${target.title} now.`;
    } else if (s.kind === "dates") {
      const sets = [];
      if (!was || was.start !== to.start || !dateValue(it, s.start)) sets.push({ ref: s.start, value: to.start });
      if (s.end && (!was || was.end !== to.end || !dateValue(it, s.end))) sets.push({ ref: s.end, value: to.end });
      if (sets.length) lanes.replace(await setDates(props.ctx.at, it, sets));
      props.ctx.say.status = `${itemTitle(it)} runs from ${shortDate(to.start)} to ${shortDate(to.end)} now.`;
    }
  } catch (e) {
    props.ctx.say.error = e instanceof Error && !("status" in e) ? e.message : refusal(e);
  } finally {
    busy.value = "";
    moving.id = "";
    moving.span = null;
  }
}

// ---- dragging ----

let drag: { it: ProjectItem; mode: DragMode; x0: number; from: Span } | null = null;
function down(e: PointerEvent, it: ProjectItem, mode: DragMode) {
  if (!props.ctx.canWrite || e.button !== 0) return;
  const from = spanOf(it, src.value);
  if (!from) return;
  e.preventDefault();
  (e.currentTarget as HTMLElement).setPointerCapture(e.pointerId);
  drag = { it, mode: src.value.kind === "iteration" ? "move" : mode, x0: e.clientX, from };
  moving.id = it.id;
  moving.span = from;
  moving.keys = false;
}
function move(e: PointerEvent) {
  if (!drag) return;
  const days = Math.round((e.clientX - drag.x0) / dayW.value);
  moving.span = snap(dragged(drag.from, drag.mode, days));
}
function up() {
  if (!drag) return;
  const d = drag;
  drag = null;
  const to = moving.span;
  if (!to || (to.start === d.from.start && to.end === d.from.end)) {
    moving.id = "";
    moving.span = null;
    return;
  }
  void write(d.it, to);
}
/** On an iteration roadmap a bar lands on an iteration: the one its start is in, or the next. */
function snap(s: Span): Span {
  if (src.value.kind !== "iteration") return s;
  const it = iterationAt(iterations.value, s.start);
  return it ? { start: it.start_date, end: iterationLast(it) } : s;
}

// ---- the keyboard ----

let held: Span | null = null;
function key(e: KeyboardEvent, it: ProjectItem) {
  if (!props.ctx.canWrite) return;
  const now = spanOf(it, src.value);
  if (!now) return;
  if (moving.id !== it.id || !moving.keys) {
    if (e.key !== " " && e.key !== "Enter") return;
    e.preventDefault();
    held = now;
    Object.assign(moving, { id: it.id, span: now, keys: true });
    props.ctx.say.status = `Picked up ${itemTitle(it)}. The arrow keys move it${src.value.kind === "dates" && src.value.end ? ", Shift and an arrow moves its end" : ""}; Space drops it, Escape puts it back.`;
    return;
  }
  const s = moving.span!;
  if (e.key === "Escape" || e.key === "Tab") {
    if (e.key === "Escape") e.preventDefault();
    Object.assign(moving, { id: "", span: null, keys: false });
    props.ctx.say.status = `${itemTitle(it)} is back where it was.`;
    return;
  }
  if (e.key === " " || e.key === "Enter") {
    e.preventDefault();
    moving.keys = false;
    if (held && (held.start !== s.start || held.end !== s.end)) void write(it, s);
    else Object.assign(moving, { id: "", span: null });
    return;
  }
  if (e.key !== "ArrowLeft" && e.key !== "ArrowRight") return;
  e.preventDefault();
  const by = e.key === "ArrowLeft" ? -1 : 1;
  let next: Span;
  if (src.value.kind === "iteration") {
    const its = iterations.value;
    const k = its.findIndex((x) => x.start_date === s.start);
    const to = its[Math.min(Math.max(k + by, 0), its.length - 1)];
    next = to ? { start: to.start_date, end: iterationLast(to) } : s;
  } else {
    const shift = src.value.kind === "dates" && !!src.value.end && e.shiftKey;
    next = dragged(s, shift ? "end" : "move", by);
  }
  moving.span = next;
  props.ctx.say.status = src.value.kind === "iteration" ? (iterationAt(iterations.value, next.start)?.title ?? "") : `${shortDate(next.start)} to ${shortDate(next.end)}`;
}

// ---- items without dates ----

const setting = ref("");
async function setOne(it: ProjectItem, which: "start" | "end" | "iteration", raw: string) {
  setting.value = "";
  const s = src.value;
  busy.value = it.id;
  props.ctx.say.error = "";
  try {
    if (s.kind === "iteration") lanes.replace(await setValue(props.ctx.at, it.id, s.field.id, raw || null));
    else if (s.kind === "dates") {
      const ref = which === "end" && s.end ? s.end : s.start;
      lanes.replace(await setDates(props.ctx.at, it, [{ ref, value: raw || null }]));
    }
  } catch (e) {
    props.ctx.say.error = refusal(e);
  } finally {
    busy.value = "";
  }
}
const label = (it: ProjectItem) => {
  const s = spanShown(it);
  return s ? `${itemTitle(it)}: ${shortDate(s.start)} to ${shortDate(s.end)}` : itemTitle(it);
};
defineExpose({ reload: lanes.reload, replace: lanes.replace, drop: lanes.drop, items: () => lanes.lanes.flatMap((l) => l.items) });
</script>

<template>
  <p v-if="src.kind === 'none'" class="box box-empty">
    A roadmap draws its items by their dates: add a date field or an iteration field to this project, or give its issues dates in their issue fields.
  </p>
  <section v-else class="roadmap box" aria-label="Roadmap">
    <header class="box-header">
      <span class="small">
        <template v-if="src.kind === 'dates'">From {{ src.start.name }}<template v-if="src.end"> to {{ src.end.name }}</template></template>
        <template v-else>By {{ src.field.name }}</template>
      </span>
      <span class="spacer" />
      <label for="rm-zoom" class="small">Zoom</label>
      <select id="rm-zoom" v-model="zoom" class="input input-small">
        <option value="month">Month</option>
        <option value="quarter">Quarter</option>
        <option value="year">Year</option>
      </select>
    </header>
    <ErrorState v-if="lane?.error" :error="lane.error" />
    <div class="scroll">
      <div class="row head" :style="{ width: `calc(280px + ${width}px)` }">
        <div class="name small muted">{{ lane?.total ?? 0 }} item{{ lane?.total === 1 ? "" : "s" }}</div>
        <div class="track scale" :style="{ width: `${width}px` }" aria-hidden="true">
          <span v-for="m in months" :key="m.left" class="month small" :style="{ left: `${m.left}px` }">{{ m.label }}</span>
          <template v-if="src.kind === 'iteration'">
            <span v-for="it in iterations" :key="it.id" class="iteration small" :style="barStyle({ start: it.start_date, end: iterationLast(it) })" :title="iterationDates(it)">{{ it.title }}</span>
          </template>
        </div>
      </div>
      <div v-for="it in items" :key="it.id" class="row" :style="{ width: `calc(280px + ${width}px)` }">
        <div class="name">
          <ItemTitle :item="it" @open="emit('open', it)" />
        </div>
        <div class="track" :style="{ width: `${width}px` }" @pointermove="move" @pointerup="up" @pointercancel="up">
          <span v-for="w in weeks" :key="w" class="week" :style="{ left: `${w}px` }" aria-hidden="true" />
          <span class="today" :style="{ left: `${x(on)}px` }" aria-hidden="true" />
          <div v-if="spanShown(it)" class="bar" :class="{ moving: moving.id === it.id, busy: busy === it.id }" :style="barStyle(spanShown(it)!)">
            <span v-if="ctx.canWrite && src.kind === 'dates'" class="edge left" aria-hidden="true" @pointerdown="down($event, it, 'start')" />
            <button
              type="button"
              class="bar-body"
              :aria-label="label(it)"
              :aria-pressed="moving.id === it.id && moving.keys ? 'true' : 'false'"
              :disabled="busy === it.id"
              @pointerdown="down($event, it, 'move')"
              @keydown="key($event, it)"
              @click.prevent
            >
              <span class="bar-text">{{ itemTitle(it) }}</span>
            </button>
            <span v-if="ctx.canWrite && src.kind === 'dates' && src.end" class="edge right" aria-hidden="true" @pointerdown="down($event, it, 'end')" />
          </div>
          <div v-else-if="ctx.canWrite" class="unset" :style="{ left: `${x(on)}px` }">
            <template v-if="setting === it.id">
              <ValueEditor
                v-if="src.kind === 'iteration'"
                kind="iteration"
                :label="`${src.field.name} of ${itemTitle(it)}`"
                value=""
                :iterations="src.field.configuration?.iterations"
                :completed="src.field.configuration?.completed_iterations"
                focus
                @set="(raw) => setOne(it, 'iteration', raw)"
                @cancel="setting = ''"
              />
              <ValueEditor v-else-if="src.kind === 'dates'" kind="date" :label="`${src.start.name} of ${itemTitle(it)}`" value="" focus @set="(raw) => setOne(it, 'start', raw)" @cancel="setting = ''" />
            </template>
            <button v-else type="button" class="btn btn-small" :disabled="busy === it.id" @click="setting = it.id">
              {{ src.kind === "iteration" ? `Set ${src.field.name}` : `Set ${src.start.name}` }}
            </button>
          </div>
          <span v-else class="unset small muted" :style="{ left: `${x(on)}px` }">No dates</span>
        </div>
      </div>
      <p v-if="lane && !lane.loading && !items.length" class="box-empty">{{ ctx.filter ? "No items match." : "No items yet." }}</p>
    </div>
    <LoadMore v-if="lane?.next || lane?.loading" :loading="!!lane?.loading" :label="`Show more (${items.length} of ${lane?.total})`" @more="lane && lanes.more(lane)" />
  </section>
</template>

<style scoped>
.roadmap {
  overflow: hidden;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}

.scroll {
  overflow-x: auto;
  max-height: calc(100vh - 240px);
}

/* base.css's .row wraps and has a gap: the name and the track must sit
   side by side with nothing between them, or the dates drift. */
.row {
  display: flex;
  flex-wrap: nowrap;
  gap: 0;
  align-items: stretch;
  min-height: 36px;
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.row.head {
  position: sticky;
  top: 0;
  z-index: 2;
  min-height: 44px;
  background: var(--color-surface-box-header);
}

.name {
  position: sticky;
  left: 0;
  z-index: 1;
  flex: 0 0 280px;
  padding: 6px 10px;
  border-right: var(--border-width) solid var(--color-border-default);
  background: var(--color-surface-box-body);
  font-size: var(--font-size-ui-sm);
}

.head .name {
  background: var(--color-surface-box-header);
}

.track {
  position: relative;
  flex: none;
}

.month {
  position: absolute;
  top: 4px;
  padding-left: 4px;
  border-left: var(--border-width) solid var(--color-border-default);
  white-space: nowrap;
}

.iteration {
  position: absolute;
  bottom: 2px;
  padding: 0 4px;
  overflow: hidden;
  border-left: var(--border-width) solid var(--color-border-input);
  color: var(--color-text-secondary);
  white-space: nowrap;
  text-overflow: ellipsis;
}

.week {
  position: absolute;
  top: 0;
  bottom: 0;
  border-left: var(--border-width) dotted var(--color-border-subtle);
}

.today {
  position: absolute;
  top: 0;
  bottom: 0;
  border-left: 2px solid var(--color-accent-border);
}

.bar {
  position: absolute;
  top: 6px;
  height: 24px;
  display: flex;
  border-radius: var(--radius-default);
  background: var(--color-accent-bg);
  color: var(--color-text-on-accent);
}

.bar.moving {
  outline: 2px solid var(--color-text-strong);
  opacity: 0.85;
}

.bar.busy {
  opacity: 0.6;
}

.bar-body {
  flex: 1;
  min-width: 0;
  padding: 0 6px;
  border: 0;
  background: none;
  color: inherit;
  font-size: var(--font-size-sm);
  text-align: left;
  cursor: grab;
  touch-action: none;
}

.bar-text {
  display: block;
  overflow: hidden;
  white-space: nowrap;
  text-overflow: ellipsis;
}

.edge {
  flex: 0 0 6px;
  cursor: ew-resize;
  touch-action: none;
}

.unset {
  position: absolute;
  top: 4px;
  display: flex;
  gap: var(--space-1);
}
</style>
