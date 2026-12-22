<script setup lang="ts">
// The subgraph around a node (traverseGraph), drawn: what uses it to the
// left, what it uses to the right, by hops. Inferred edges are dashed.
// The same subgraph comes as a Mermaid flowchart to copy into a document.
import { computed, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { GraphNode } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { DIAGRAM_EDGE_KINDS, edgeLabel, kindLabel, layoutSubgraph } from "@/lib/graph";
import { graphNodeLink, type RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; gitRef: string; node: GraphNode }>();
const router = useRouter();

const depth = ref(2);
const direction = ref<"any" | "in" | "out">("any");
const containment = ref(false);
const LIMIT = 40;
watch(
  () => props.node.key,
  () => (containment.value = props.node.kind === "file" || props.node.kind === "package"),
  { immediate: true },
);

const sub = useLoad(
  () => [props.repo, props.gitRef, props.node.key, depth.value, direction.value, containment.value],
  () =>
    call(
      api.GET("/repos/{owner}/{repo}/graph/nodes/{key}/traverse", {
        params: {
          path: { ...props.repo, key: props.node.key },
          query: {
            ref: props.gitRef,
            depth: depth.value,
            direction: direction.value,
            limit: LIMIT,
            diagram: "mermaid",
            ...(containment.value ? {} : { edge_kind: [...DIAGRAM_EDGE_KINDS] }),
          },
        },
      }),
    ),
);

const COL = 230;
const ROW = 42;
const W = 184;
const H = 30;
const PAD = 12;

const drawn = computed(() => {
  const s = sub.data;
  if (!s) return undefined;
  const byKey = new Map<string, GraphNode>([[s.root.key, s.root], ...s.nodes.map((n) => [n.key, n] as const)]);
  const layout = layoutSubgraph(s.root.key, [...byKey.keys()], s.edges);
  const first = layout.columns[0] ?? 0;
  const pos = (k: string) => {
    const l = layout.nodes.get(k)!;
    return { x: PAD + (l.column - first) * COL, y: PAD + l.row * ROW };
  };
  const boxes = [...layout.nodes.values()].map((l) => ({ ...pos(l.key), node: byKey.get(l.key)!, root: l.key === s.root.key }));
  const edges = s.edges
    .filter((e) => e.src !== e.dst && layout.nodes.has(e.src) && layout.nodes.has(e.dst))
    .map((e, i) => {
      const a = pos(e.src);
      const b = pos(e.dst);
      let d: string;
      if (a.x === b.x) {
        // The same column: a loop out to the right.
        const x = a.x + W;
        d = `M${x},${a.y + H / 2} C${x + 40},${a.y + H / 2} ${x + 40},${b.y + H / 2} ${x},${b.y + H / 2}`;
      } else {
        const fwd = b.x > a.x;
        const x1 = fwd ? a.x + W : a.x;
        const x2 = fwd ? b.x : b.x + W;
        const mid = (x1 + x2) / 2;
        d = `M${x1},${a.y + H / 2} C${mid},${a.y + H / 2} ${mid},${b.y + H / 2} ${x2},${b.y + H / 2}`;
      }
      return { id: `${i}:${e.src}>${e.dst}:${e.edge_kind}`, d, src: e.src, dst: e.dst, kind: e.edge_kind, inferred: e.provenance !== "extracted" };
    });
  return {
    boxes,
    edges,
    width: PAD * 2 + (layout.columns.length - 1) * COL + W + 44,
    height: PAD * 2 + Math.max(1, layout.rows) * ROW - (ROW - H),
    leftmost: first,
    columns: layout.columns,
  };
});

const hover = ref("");
const lit = (e: { src: string; dst: string }) => !!hover.value && (e.src === hover.value || e.dst === hover.value);
const short = (s: string, n: number) => (s.length > n ? `${s.slice(0, Math.max(1, n - 1))}…` : s);
// Monospace 12px names beside a 10px kind: about 7.2px and 5.6px a character.
const nameRoom = (kind: string) => Math.floor((W - 26 - Math.min(kind.length, 9) * 5.6) / 7.2);
const open = (key: string) => void router.push(graphNodeLink(props.repo, key, props.gitRef, "diagram"));
const href = (key: string) => router.resolve(graphNodeLink(props.repo, key, props.gitRef, "diagram")).href;

const copied = ref(false);
async function copyMermaid() {
  if (!sub.data?.mermaid) return;
  await navigator.clipboard.writeText(sub.data.mermaid);
  copied.value = true;
  setTimeout(() => (copied.value = false), 2000);
}
</script>

<template>
  <section class="box" aria-labelledby="diagram-h">
    <header class="box-header wrap">
      <Icon name="workflow" class="secondary" />
      <h2 id="diagram-h" class="h">Around {{ node.name }}</h2>
      <span class="spacer" />
      <label class="small ctl">
        <span class="muted">Hops</span>
        <select v-model.number="depth" class="input input-small">
          <option v-for="n in 3" :key="n" :value="n">{{ n }}</option>
        </select>
      </label>
      <div class="btn-group" role="group" aria-label="Direction">
        <button type="button" class="btn btn-small" :aria-pressed="direction === 'in'" @click="direction = 'in'">Uses it</button>
        <button type="button" class="btn btn-small" :aria-pressed="direction === 'any'" @click="direction = 'any'">Both</button>
        <button type="button" class="btn btn-small" :aria-pressed="direction === 'out'" @click="direction = 'out'">It uses</button>
      </div>
      <label class="small ctl"><input v-model="containment" type="checkbox" /> Containment</label>
      <button type="button" class="btn btn-small" :disabled="!sub.data?.mermaid" @click="copyMermaid">
        <Icon name="copy" />{{ copied ? "Copied" : "Copy Mermaid" }}
      </button>
    </header>
    <ErrorState v-if="sub.error" :error="sub.error" />
    <Loading v-else-if="sub.loading && !sub.data" />
    <template v-else-if="drawn && sub.data">
      <p v-if="!drawn.edges.length" class="box-empty">Nothing within {{ depth }} {{ depth === 1 ? "hop" : "hops" }} along these edges.</p>
      <div v-else class="canvas" :class="{ busy: sub.loading }">
        <svg :width="drawn.width" :height="drawn.height" :viewBox="`0 0 ${drawn.width} ${drawn.height}`" role="img" :aria-label="`The code around ${node.name}`">
          <defs>
            <marker id="arrow" viewBox="0 0 8 8" refX="7" refY="4" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
              <path d="M0,0 L8,4 L0,8 z" class="arrowhead" />
            </marker>
          </defs>
          <g class="edges">
            <path
              v-for="e in drawn.edges"
              :key="e.id"
              :d="e.d"
              class="edge"
              :class="{ inferred: e.inferred, lit: lit(e), dim: hover && !lit(e) }"
              marker-end="url(#arrow)"
            >
              <title>{{ edgeLabel("out", e.kind) }}</title>
            </path>
          </g>
          <a
            v-for="b in drawn.boxes"
            :key="b.node.key"
            :href="href(b.node.key)"
            class="node"
            :class="{ root: b.root, dim: hover && hover !== b.node.key }"
            @click.prevent="b.root || open(b.node.key)"
            @mouseenter="hover = b.node.key"
            @mouseleave="hover = ''"
            @focus="hover = b.node.key"
            @blur="hover = ''"
          >
            <title>{{ kindLabel(b.node.kind) }} {{ b.node.qualified_name || b.node.name }} · {{ b.node.file }}</title>
            <rect :x="b.x" :y="b.y" :width="W" :height="H" rx="6" />
            <text :x="b.x + 10" :y="b.y + H / 2 + 4" class="label">{{ short(b.node.name, nameRoom(kindLabel(b.node.kind))) }}</text>
            <text :x="b.x + W - 8" :y="b.y + H / 2 + 4" text-anchor="end" class="kind">{{ short(kindLabel(b.node.kind), 9) }}</text>
          </a>
        </svg>
      </div>
      <p class="box-row muted small legend">
        <span>Left: what uses {{ node.name }} · right: what it uses</span>
        <span class="key"><svg width="28" height="8" aria-hidden="true"><line x1="0" y1="4" x2="28" y2="4" class="edge" /></svg> found in the code</span>
        <span class="key"><svg width="28" height="8" aria-hidden="true"><line x1="0" y1="4" x2="28" y2="4" class="edge inferred" /></svg> inferred</span>
        <span v-if="sub.data.capped">The nearest {{ LIMIT }} are drawn.</span>
        <span v-if="sub.data.stale">The graph changed in the last few minutes.</span>
      </p>
    </template>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.wrap {
  flex-wrap: wrap;
  row-gap: var(--space-2);
}

.ctl {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 6px;
}

.btn[aria-pressed="true"] {
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
}

.canvas {
  overflow: auto;
  max-height: 70vh;
  background: var(--color-surface-inset);
}

.canvas.busy {
  opacity: 0.6;
}

svg {
  display: block;
}

.edge {
  fill: none;
  stroke: var(--color-text-muted);
  stroke-width: 1.25;
  opacity: 0.55;
}

.edge.inferred {
  stroke-dasharray: 4 3;
}

.edge.lit {
  stroke: var(--color-accent-bg);
  opacity: 1;
  stroke-width: 2;
}

.edge.dim {
  opacity: 0.15;
}

.arrowhead {
  fill: var(--color-text-muted);
}

.node rect {
  fill: var(--color-surface-box-body);
  stroke: var(--color-border-default);
}

.node:hover rect,
.node:focus-visible rect {
  stroke: var(--color-accent-bg);
}

.node.root rect {
  stroke: var(--color-accent-bg);
  stroke-width: 2;
}

.node.dim {
  opacity: 0.45;
}

.node {
  cursor: pointer;
  outline: none;
}

.node.root {
  cursor: default;
}

.label {
  fill: var(--color-text-default);
  font-family: var(--font-mono);
  font-size: 12px;
}

.kind {
  fill: var(--color-text-muted);
  font-size: 10px;
}

.legend {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2) var(--space-4);
  margin: 0;
}

.key {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
</style>
