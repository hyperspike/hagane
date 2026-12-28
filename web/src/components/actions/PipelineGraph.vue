<script setup lang="ts">
// A run's jobs drawn by their needs: a column per step back through them,
// a matrix's jobs (and a call's) in one node. Each job links to its log;
// the lines are drawn between the nodes as laid out, again whenever the
// jobs or the size change.
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import type { WorkflowJob } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { duration, finished, statusClass, statusIcon, statusWords } from "@/lib/actions";
import { runLink, type RepoRef } from "@/lib/links";
import { calledLabel, memberLabel, pipeline } from "@/lib/pipeline";

const props = defineProps<{ repo: RepoRef; run: number; jobs: WorkflowJob[]; selected?: number | undefined }>();

const graph = computed(() => pipeline(props.jobs));
const statusOf = computed(() => new Map(graph.value.columns.flat().map((n) => [n.key, n.status])));

const box = ref<HTMLElement>();
const lines = ref<{ d: string; done: boolean; key: string }[]>([]);
const size = ref({ w: 0, h: 0 });
function draw() {
  const el = box.value;
  if (!el) return;
  const origin = el.getBoundingClientRect();
  const at = new Map<string, DOMRect>();
  for (const n of el.querySelectorAll<HTMLElement>("[data-node]")) at.set(n.dataset.node!, n.getBoundingClientRect());
  size.value = { w: el.scrollWidth, h: el.scrollHeight };
  lines.value = graph.value.edges.flatMap((e) => {
    const a = at.get(e.from);
    const b = at.get(e.to);
    if (!a || !b) return [];
    const x1 = a.right - origin.left + el.scrollLeft;
    const y1 = a.top + Math.min(a.height / 2, 18) - origin.top + el.scrollTop;
    const x2 = b.left - origin.left + el.scrollLeft;
    const y2 = b.top + Math.min(b.height / 2, 18) - origin.top + el.scrollTop;
    const mid = (x1 + x2) / 2;
    return [{ d: `M${x1},${y1} C${mid},${y1} ${mid},${y2} ${x2},${y2}`, done: finished(statusOf.value.get(e.from) ?? ""), key: `${e.from}>${e.to}` }];
  });
}
watch(
  () => props.jobs,
  () => void nextTick(draw),
  { deep: true },
);
let ro: ResizeObserver | undefined;
onMounted(() => {
  void nextTick(draw);
  if (typeof ResizeObserver !== "undefined" && box.value) {
    ro = new ResizeObserver(() => draw());
    ro.observe(box.value);
  }
});
onBeforeUnmount(() => ro?.disconnect());
</script>

<template>
  <section class="box pipe" aria-labelledby="pg-h">
    <h3 id="pg-h" class="box-header hh">Graph</h3>
    <div ref="box" class="canvas">
      <svg class="edges" :width="size.w" :height="size.h" aria-hidden="true">
        <path v-for="l in lines" :key="l.key" :d="l.d" :class="{ done: l.done }" />
      </svg>
      <ol class="cols">
        <li v-for="(col, c) in graph.columns" :key="c" class="col">
          <ol class="nodes">
            <li v-for="n in col" :key="n.key" class="node" :data-node="n.key" :class="{ on: n.jobs.some((j) => j.id === selected) }">
              <RouterLink
                v-if="n.jobs.length === 1 && !n.called.length"
                :to="runLink(repo, run, n.jobs[0]!.id)"
                replace
                class="head link-plain"
                :aria-current="n.jobs[0]!.id === selected ? 'true' : undefined"
              >
                <Icon :name="statusIcon[n.status]" :class="statusClass[n.status]" :size="14" :aria-label="statusWords[n.status]" role="img" />
                <span class="grow ellipsis" :title="n.jobs[0]!.name">{{ n.jobs[0]!.name }}</span>
                <span class="small secondary">{{ duration(n.jobs[0]!.started_at, n.jobs[0]!.finished_at) }}</span>
              </RouterLink>
              <template v-else>
                <div class="head">
                  <Icon :name="statusIcon[n.status]" :class="statusClass[n.status]" :size="14" :aria-label="statusWords[n.status]" role="img" />
                  <span class="grow ellipsis" :title="n.key">{{ n.jobs.length === 1 ? n.jobs[0]!.name : n.key }}</span>
                  <span v-if="n.jobs.length > 1" class="small secondary">{{ n.jobs.length }} jobs</span>
                </div>
                <ul class="members">
                  <li v-for="j in n.jobs.length > 1 ? n.jobs : []" :key="j.id">
                    <RouterLink :to="runLink(repo, run, j.id)" replace class="member link-plain" :class="{ on: j.id === selected }" :aria-current="j.id === selected ? 'true' : undefined">
                      <Icon :name="statusIcon[j.status]" :class="statusClass[j.status]" :size="12" :aria-label="statusWords[j.status]" role="img" />
                      <span class="ellipsis" :title="j.name">{{ memberLabel(n.key, j.name) }}</span>
                    </RouterLink>
                  </li>
                  <li v-for="j in n.called" :key="j.id">
                    <RouterLink :to="runLink(repo, run, j.id)" replace class="member link-plain" :class="{ on: j.id === selected }" :aria-current="j.id === selected ? 'true' : undefined">
                      <Icon :name="statusIcon[j.status]" :class="statusClass[j.status]" :size="12" :aria-label="statusWords[j.status]" role="img" />
                      <span class="ellipsis" :title="j.name">{{ calledLabel(n.jobs[0]!.name, j.name) }}</span>
                    </RouterLink>
                  </li>
                  <li v-if="n.jobs.length === 1 && !n.called.length" class="small secondary">Its workflow isn't called yet.</li>
                </ul>
              </template>
            </li>
          </ol>
        </li>
      </ol>
    </div>
  </section>
</template>

<style scoped>
.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.canvas {
  position: relative;
  overflow-x: auto;
  padding: var(--space-4);
}

.edges {
  position: absolute;
  top: 0;
  left: 0;
  pointer-events: none;
}

.edges path {
  fill: none;
  stroke: var(--color-border-default);
  stroke-width: 1.5;
  stroke-dasharray: 4 3;
}

.edges path.done {
  stroke-dasharray: none;
}

.cols,
.nodes,
.members {
  margin: 0;
  padding: 0;
  list-style: none;
}

.cols {
  position: relative;
  display: flex;
  align-items: flex-start;
  gap: var(--space-8);
}

.nodes {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.node {
  width: 220px;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
}

.node.on {
  border-color: var(--color-accent-border);
}

.head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-2) var(--space-3);
}

a.head:hover,
.member:hover {
  background: var(--color-surface-inset);
}

.members {
  border-top: var(--border-width) solid var(--color-border-subtle);
  max-height: 12rem;
  overflow-y: auto;
}

.members > li.small {
  padding: var(--space-1) var(--space-3);
}

.member {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: var(--space-1) var(--space-3);
  font-size: var(--font-size-sm);
}

.member.on {
  font-weight: var(--font-weight-semibold);
  background: var(--color-surface-inset);
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
