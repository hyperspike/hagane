<script setup lang="ts">
// A graph's size at a glance: files, nodes and edges, and its node kinds
// as a stacked bar with a legend.
import { computed } from "vue";
import type { GraphReport } from "@/api/types";
import { formatCount, kindLabel, share, topKinds } from "@/lib/graph";

const props = defineProps<{ report: GraphReport }>();
const kinds = computed(() => topKinds(props.report.stats.nodes_by_kind));
const total = computed(() => kinds.value.reduce((s, k) => s + k.count, 0));
const stats = computed(() => [
  { label: "Files", value: props.report.stats.files },
  { label: "Nodes", value: props.report.stats.nodes },
  { label: "Edges", value: props.report.stats.edges },
  { label: "Import cycles", value: props.report.import_cycles },
]);
</script>

<template>
  <section class="box" aria-labelledby="graph-summary-h">
    <header class="box-header"><h2 id="graph-summary-h" class="h">Overview</h2></header>
    <div class="box-body summary">
      <dl class="stats">
        <div v-for="s in stats" :key="s.label" class="stat">
          <dt class="muted small">{{ s.label }}</dt>
          <dd class="value" :class="{ 'text-danger': s.label === 'Import cycles' && s.value > 0 }">{{ formatCount(s.value) }}</dd>
        </div>
      </dl>
      <template v-if="kinds.length">
        <div class="kinds-bar" aria-hidden="true">
          <span v-for="(k, i) in kinds" :key="k.kind" class="seg" :class="`seg-${i}`" :style="{ width: `${share(k.count, total)}%` }" />
        </div>
        <ul class="legend small" aria-label="Nodes by kind">
          <li v-for="(k, i) in kinds" :key="k.kind">
            <span class="swatch" :class="`seg-${i}`" aria-hidden="true" />{{ kindLabel(k.kind) }}
            <span class="muted">{{ formatCount(k.count) }}</span>
          </li>
        </ul>
      </template>
    </div>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.summary {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stats {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-6);
  margin: 0;
}

.stat dd {
  margin: 0;
}

.value {
  font-size: var(--font-size-lg);
  font-weight: var(--font-weight-semibold);
  color: var(--color-text-strong);
}

.kinds-bar {
  display: flex;
  height: 8px;
  overflow: hidden;
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
  gap: 2px;
}

.seg {
  display: block;
  height: 100%;
}

.legend {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1) var(--space-4);
  margin: 0;
  padding: 0;
  list-style: none;
}

.legend li {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}

.swatch {
  display: inline-block;
  width: 10px;
  height: 10px;
  border-radius: 50%;
}

/* Kinds are ordered by count, so the colours rank, they don't name: the
   syntax palette is themed for light, dark and colour-blind already. */
.seg-0 { background: var(--color-syntax-k); }
.seg-1 { background: var(--color-syntax-f); }
.seg-2 { background: var(--color-syntax-s); }
.seg-3 { background: var(--color-syntax-t); }
.seg-4 { background: var(--color-syntax-n); }
.seg-5 { background: var(--color-text-muted); }
</style>
