<script setup lang="ts">
// The whole graph drawn on a canvas, at the analytics' stored layout
// (getGraphLayout): thousands of nodes, which SVG would make slow. Drag
// to pan, wheel or +/− to zoom, arrow keys to pan, 0 to fit. Hovering a
// node names it; clicking opens its page. Colour shows community, for the
// largest three only (lib/graphmap.ts); the page's community table is the
// same picture in text.
import { computed, onMounted, onUnmounted, ref, shallowRef, watch } from "vue";
import type { GraphLayout, GraphLayoutNode } from "@/api/types";
import { kindLabel } from "@/lib/graph";
import { fit, HitGrid, nodeRadius, zoomAt, type View } from "@/lib/graphmap";

const props = defineProps<{
  layout: GraphLayout;
  slots: Map<number, number>;
  // A community to pick out: the others fade.
  highlight?: number | undefined;
  communityLabel: (id: number | undefined) => string;
}>();
const emit = defineEmits<{ open: [node: GraphLayoutNode] }>();

// Nodes labelled by name: the most connected (nodes come most connected
// first), never every one.
const LABELS = 12;
const HIT_PX = 6;

const wrap = ref<HTMLDivElement>();
const canvas = ref<HTMLCanvasElement>();
const size = ref({ w: 0, h: 0 });
const view = shallowRef<View>({ k: 1, tx: 0, ty: 0 });
const hover = ref(-1);
const tip = ref({ x: 0, y: 0 });

const nodes = computed(() => props.layout.nodes);
// The grid's cell is a layout unit size in which the hit radius fits at
// the fitted zoom; zoomed out further, the search scans every node.
const grid = computed(() => {
  const v = fit(nodes.value, Math.max(size.value.w, 1), Math.max(size.value.h, 1));
  const cell = Math.max((HIT_PX * 2) / v.k, 1e-6);
  return { cell, index: new HitGrid(nodes.value, cell) };
});

let colours = { slot: ["#257de0", "#f47230", "#00b894"], other: "#a1a1aa", edge: "#71717a", surface: "#fafafa", text: "#18181b" };
function readColours() {
  if (!wrap.value) return;
  const cs = getComputedStyle(wrap.value);
  const v = (n: string, d: string) => cs.getPropertyValue(n).trim() || d;
  colours = {
    slot: [v("--map-1", colours.slot[0]!), v("--map-2", colours.slot[1]!), v("--map-3", colours.slot[2]!)],
    other: v("--map-other", colours.other),
    edge: v("--map-edge", colours.edge),
    surface: v("--map-surface", colours.surface),
    text: v("--map-text", colours.text),
  };
}

const colourOf = (n: GraphLayoutNode) => {
  const s = n.community === undefined ? undefined : props.slots.get(n.community);
  return s === undefined ? colours.other : colours.slot[s]!;
};

let frame = 0;
function draw() {
  frame = 0;
  const c = canvas.value;
  const ctx = c?.getContext("2d");
  if (!c || !ctx) return;
  const dpr = window.devicePixelRatio || 1;
  const { w, h } = size.value;
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, w, h);
  const { k, tx, ty } = view.value;
  const ns = nodes.value;
  const hl = props.highlight;
  const picked = (n: GraphLayoutNode | undefined) => hl === undefined || n?.community === hl;

  // Edges: thin and recessive, under the nodes.
  ctx.lineWidth = 1;
  ctx.strokeStyle = colours.edge;
  for (const pass of hl === undefined ? [true] : [false, true]) {
    ctx.globalAlpha = pass ? 0.22 : 0.06;
    ctx.beginPath();
    for (const e of props.layout.edges) {
      const a = ns[e.s];
      const b = ns[e.t];
      if (!a || !b || (hl !== undefined && (picked(a) || picked(b)) !== pass)) continue;
      ctx.moveTo(a.x * k + tx, a.y * k + ty);
      ctx.lineTo(b.x * k + tx, b.y * k + ty);
    }
    ctx.stroke();
  }

  // Nodes, least connected first so hubs sit on top, each ringed with the
  // surface so overlapping ones stay apart.
  ctx.lineWidth = 1.5;
  ctx.strokeStyle = colours.surface;
  for (let i = ns.length - 1; i >= 0; i--) {
    const n = ns[i]!;
    const x = n.x * k + tx;
    const y = n.y * k + ty;
    const r = nodeRadius(n.degree, k);
    if (x < -r || y < -r || x > w + r || y > h + r) continue;
    ctx.globalAlpha = picked(n) ? 1 : 0.18;
    ctx.fillStyle = colourOf(n);
    ctx.beginPath();
    ctx.arc(x, y, r, 0, Math.PI * 2);
    ctx.fill();
    ctx.stroke();
  }
  ctx.globalAlpha = 1;

  // Names of the biggest hubs (of the picked community, when one is),
  // in the text colour on a surface halo.
  ctx.font = "12px system-ui, sans-serif";
  ctx.textBaseline = "middle";
  ctx.lineJoin = "round";
  // A label that would overlap one already placed is skipped.
  const placed: { x: number; y: number; w: number; h: number }[] = [];
  for (const n of ns) {
    if (placed.length >= LABELS) break;
    if (!picked(n)) continue;
    const x = n.x * k + tx + nodeRadius(n.degree, k) + 4;
    const y = n.y * k + ty;
    const box = { x: x - 2, y: y - 9, w: ctx.measureText(n.name).width + 4, h: 18 };
    if (box.x > w || box.y > h || box.x + box.w < 0 || box.y + box.h < 0) continue;
    if (placed.some((b) => box.x < b.x + b.w && b.x < box.x + box.w && box.y < b.y + b.h && b.y < box.y + box.h)) continue;
    placed.push(box);
    ctx.lineWidth = 3;
    ctx.strokeStyle = colours.surface;
    ctx.strokeText(n.name, x, y);
    ctx.fillStyle = colours.text;
    ctx.fillText(n.name, x, y);
  }

  const hn = ns[hover.value];
  if (hn) {
    ctx.lineWidth = 2;
    ctx.strokeStyle = colours.text;
    ctx.beginPath();
    ctx.arc(hn.x * k + tx, hn.y * k + ty, nodeRadius(hn.degree, k) + 2, 0, Math.PI * 2);
    ctx.stroke();
  }
}
const redraw = () => {
  if (!frame) frame = requestAnimationFrame(draw);
};

function resize() {
  const el = wrap.value;
  const c = canvas.value;
  if (!el || !c) return;
  const w = el.clientWidth;
  const h = el.clientHeight;
  const first = size.value.w === 0;
  size.value = { w, h };
  const dpr = window.devicePixelRatio || 1;
  c.width = Math.round(w * dpr);
  c.height = Math.round(h * dpr);
  if (first) view.value = fit(nodes.value, w, h);
  redraw();
}
const reset = () => {
  view.value = fit(nodes.value, size.value.w, size.value.h);
  redraw();
};
const zoom = (factor: number, sx = size.value.w / 2, sy = size.value.h / 2) => {
  const f = fit(nodes.value, size.value.w, size.value.h);
  view.value = zoomAt(view.value, factor, sx, sy, f.k / 4, f.k * 200);
  redraw();
};
const pan = (dx: number, dy: number) => {
  view.value = { ...view.value, tx: view.value.tx + dx, ty: view.value.ty + dy };
  redraw();
};

// The node under a screen point, or -1.
function hit(sx: number, sy: number): number {
  const { k, tx, ty } = view.value;
  const x = (sx - tx) / k;
  const y = (sy - ty) / k;
  const radius = HIT_PX / k;
  const g = grid.value;
  if (radius <= g.cell) return g.index.nearest(x, y, radius);
  let best = -1;
  let bestD = radius * radius;
  nodes.value.forEach((n, i) => {
    const d = (n.x - x) ** 2 + (n.y - y) ** 2;
    if (d <= bestD) [best, bestD] = [i, d];
  });
  return best;
}

let drag: { x: number; y: number; moved: boolean } | undefined;
function onDown(e: PointerEvent) {
  drag = { x: e.clientX, y: e.clientY, moved: false };
  canvas.value?.setPointerCapture(e.pointerId);
}
function onMove(e: PointerEvent) {
  const rect = canvas.value!.getBoundingClientRect();
  if (drag) {
    const dx = e.clientX - drag.x;
    const dy = e.clientY - drag.y;
    if (drag.moved || Math.abs(dx) + Math.abs(dy) > 3) {
      drag.moved = true;
      drag.x = e.clientX;
      drag.y = e.clientY;
      hover.value = -1;
      pan(dx, dy);
      return;
    }
  }
  const sx = e.clientX - rect.left;
  const sy = e.clientY - rect.top;
  const i = hit(sx, sy);
  if (i !== hover.value) {
    hover.value = i;
    redraw();
  }
  tip.value = { x: sx, y: sy };
}
function onUp(e: PointerEvent) {
  const wasDrag = drag?.moved;
  drag = undefined;
  if (wasDrag) return;
  const rect = canvas.value!.getBoundingClientRect();
  const i = hit(e.clientX - rect.left, e.clientY - rect.top);
  const n = nodes.value[i];
  if (n) emit("open", n);
}
function onLeave() {
  if (hover.value !== -1) {
    hover.value = -1;
    redraw();
  }
}
function onWheel(e: WheelEvent) {
  const rect = canvas.value!.getBoundingClientRect();
  zoom(Math.exp(-e.deltaY * 0.0015), e.clientX - rect.left, e.clientY - rect.top);
}
function onKey(e: KeyboardEvent) {
  const step = 60;
  const keys: Record<string, () => void> = {
    "+": () => zoom(1.4),
    "=": () => zoom(1.4),
    "-": () => zoom(1 / 1.4),
    "0": reset,
    ArrowLeft: () => pan(step, 0),
    ArrowRight: () => pan(-step, 0),
    ArrowUp: () => pan(0, step),
    ArrowDown: () => pan(0, -step),
  };
  const f = keys[e.key];
  if (f) {
    e.preventDefault();
    f();
  }
}

let ro: ResizeObserver | undefined;
let mo: MutationObserver | undefined;
const media = window.matchMedia("(prefers-color-scheme: dark)");
const themeChanged = () => (readColours(), redraw());
onMounted(() => {
  readColours();
  ro = new ResizeObserver(resize);
  if (wrap.value) ro.observe(wrap.value);
  mo = new MutationObserver(themeChanged);
  mo.observe(document.documentElement, { attributes: true, attributeFilter: ["data-theme", "data-brand", "data-cvd"] });
  media.addEventListener("change", themeChanged);
  resize();
});
onUnmounted(() => {
  ro?.disconnect();
  mo?.disconnect();
  media.removeEventListener("change", themeChanged);
  if (frame) cancelAnimationFrame(frame);
});
watch(
  () => props.layout,
  () => {
    hover.value = -1;
    reset();
  },
);
watch(() => [props.highlight, props.slots], redraw);

const hovered = computed(() => nodes.value[hover.value]);
const summary = computed(
  () =>
    `The code graph drawn whole: ${props.layout.nodes.length} of its ${props.layout.total} positioned nodes and ${props.layout.edges.length} edges. ` +
    "Use the arrow keys to pan, plus and minus to zoom, and 0 to fit. The community table below lists the same structure.",
);
</script>

<template>
  <div ref="wrap" class="map">
    <canvas
      ref="canvas"
      class="map-canvas"
      tabindex="0"
      role="img"
      :aria-label="summary"
      :style="{ cursor: hovered ? 'pointer' : 'grab' }"
      @pointerdown="onDown"
      @pointermove="onMove"
      @pointerup="onUp"
      @pointerleave="onLeave"
      @wheel.prevent="onWheel"
      @keydown="onKey"
    />
    <div class="map-controls">
      <button type="button" class="btn btn-small" aria-label="Zoom in" @click="zoom(1.4)">+</button>
      <button type="button" class="btn btn-small" aria-label="Zoom out" @click="zoom(1 / 1.4)">−</button>
      <button type="button" class="btn btn-small" @click="reset">Fit</button>
    </div>
    <div v-if="hovered" class="map-tip small" :style="{ left: `${tip.x + 14}px`, top: `${tip.y + 14}px` }" role="status">
      <div class="strong">{{ hovered.name }}</div>
      <div class="muted">{{ kindLabel(hovered.kind) }} · {{ hovered.degree }} {{ hovered.degree === 1 ? "link" : "links" }}</div>
      <div class="mono muted">{{ hovered.file }}</div>
      <div v-if="hovered.community !== undefined" class="muted">{{ communityLabel(hovered.community) }}</div>
    </div>
  </div>
</template>

<style scoped>
/* The map's colours (validated: three categorical slots read all-pairs, in
   both modes; the light slots' sub-3:1 contrast is relieved by the legend
   and the community table). */
.map {
  --map-1: #257de0;
  --map-2: #f47230;
  --map-3: #00b894;
  --map-other: #a1a1aa;
  --map-edge: #71717a;
  --map-surface: var(--color-surface-box-body);
  --map-text: var(--color-text-strong);
  position: relative;
  height: min(70vh, 720px);
  min-height: 360px;
  overflow: hidden;
  background: var(--map-surface);
}

:root[data-theme="dark"] .map {
  --map-1: #338ced;
  --map-2: #e76624;
  --map-3: #00a888;
  --map-other: #5c6773;
  --map-edge: #8a97a6;
}

@media (prefers-color-scheme: dark) {
  :root[data-theme="auto"] .map {
    --map-1: #338ced;
    --map-2: #e76624;
    --map-3: #00a888;
    --map-other: #5c6773;
    --map-edge: #8a97a6;
  }
}

.map-canvas {
  display: block;
  width: 100%;
  height: 100%;
  touch-action: none;
}

.map-canvas:focus-visible {
  outline: 2px solid var(--color-focus, var(--color-accent-border));
  outline-offset: -2px;
}

.map-controls {
  position: absolute;
  top: var(--space-2);
  right: var(--space-2);
  display: flex;
  gap: var(--space-1);
}

.map-tip {
  position: absolute;
  max-width: 320px;
  padding: var(--space-2);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
  box-shadow: 0 4px 12px rgb(0 0 0 / 0.15);
  pointer-events: none;
  overflow-wrap: anywhere;
}
</style>
