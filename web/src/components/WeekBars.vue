<script setup lang="ts">
// Commits by week as thin bars from a shared baseline (D7). One series:
// the accent colour, no legend; each bar says its count on hover.
import { computed } from "vue";

const props = withDefaults(defineProps<{ counts: number[]; weeks: string[]; height?: number; label: string; max?: number }>(), { height: 96 });
const W = 6; // bar width
const GAP = 2; // surface gap between bars
const width = computed(() => props.counts.length * (W + GAP));
const top = computed(() => Math.max(1, props.max ?? Math.max(...props.counts, 1)));
const bar = (n: number) => (n ? Math.max(2, (n / top.value) * (props.height - 2)) : 0);
const title = (i: number) => `${props.counts[i]} ${props.counts[i] === 1 ? "commit" : "commits"}, week of ${props.weeks[i]}`;
</script>

<template>
  <svg class="bars" :viewBox="`0 0 ${width} ${height}`" :height="height" preserveAspectRatio="none" role="img" :aria-label="label">
    <line :x1="0" :x2="width" :y1="height - 0.5" :y2="height - 0.5" class="base" />
    <g v-for="(n, i) in counts" :key="i">
      <rect class="hit" :x="i * (W + GAP)" y="0" :width="W + GAP" :height="height"><title>{{ title(i) }}</title></rect>
      <rect v-if="n" class="bar" :x="i * (W + GAP) + GAP / 2" :y="height - bar(n)" :width="W" :height="bar(n)" rx="1.5"><title>{{ title(i) }}</title></rect>
    </g>
  </svg>
</template>

<style scoped>
.bars {
  display: block;
  width: 100%;
}

.base {
  stroke: var(--color-border-default);
  stroke-width: 1;
}

.hit {
  fill: transparent;
}

.hit:hover + .bar,
.bar:hover {
  fill: var(--color-accent-border);
}

.bar {
  fill: var(--color-accent-bg);
}
</style>
