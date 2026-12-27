<script setup lang="ts">
// One job's log, by step: each step folds open (a failed or running one
// starts open), with the runner's groups folding inside it. While the
// job runs, its log is followed (streamJobLogs) from where the last lines
// ended, and polled instead if following fails.
import { computed, onBeforeUnmount, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { WorkflowJob } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { duration, finished, statusClass, statusIcon, type JobStatus } from "@/lib/actions";
import { groups } from "@/lib/joblog";
import type { RepoRef } from "@/lib/links";
import { ApiError, call } from "@/lib/load";
import { readLines } from "@/lib/ndjson";

const props = defineProps<{ repo: RepoRef; job: WorkflowJob; attempt: number }>();
type Raw = { index: number; at: string; content: string };
const lines = ref<Raw[]>([]);
const complete = ref(false);
const loaded = ref(false);
const error = ref<ApiError | null>(null);
const asApiError = (e: unknown) => (e instanceof ApiError ? e : new ApiError(0, { title: "Error", detail: e instanceof Error ? e.message : String(e) }));
let cursor: string | undefined;
let timer: ReturnType<typeof setTimeout> | undefined;
let following: AbortController | undefined;
let gen = 0;
// The attempt being read, fixed when reading starts: the prop can change under a poll.
let att = 0;

async function fetchMore(g: number) {
  if (att < 1) return;
  try {
    for (;;) {
      const page = await call(
        api.GET("/repos/{owner}/{repo}/actions/jobs/{job_id}/logs", {
          params: { path: { ...props.repo, job_id: props.job.id }, query: { limit: 10000, attempt: att, ...(cursor ? { cursor } : {}) } },
        }),
      );
      if (g !== gen) return;
      lines.value.push(...page.lines);
      cursor = page.next_cursor || cursor;
      complete.value = page.complete;
      if (page.complete || page.lines.length < 10000) break;
    }
    loaded.value = true;
    error.value = null;
  } catch (e) {
    if (g === gen) error.value = asApiError(e);
  }
  if (g === gen && !complete.value && !finishedJob.value) {
    if (error.value) timer = setTimeout(() => void fetchMore(g), 2000);
    else void follow(g);
  }
}

// follow reads the log as the runner writes it, following again when a
// stream ends (each lasts 10 minutes) until the log is complete; when it
// can't, it goes back to polling.
async function follow(g: number) {
  const ac = new AbortController();
  following = ac;
  try {
    const res = await api.GET("/repos/{owner}/{repo}/actions/jobs/{job_id}/logs/stream", {
      params: { path: { ...props.repo, job_id: props.job.id }, query: { attempt: att, ...(cursor ? { cursor } : {}) } },
      parseAs: "stream",
      signal: ac.signal,
    });
    if (!res.response.ok || !res.data) throw new ApiError(res.response.status, undefined);
    for await (const page of readLines<{ lines: Raw[]; next_cursor: string; complete: boolean }>(res.data)) {
      if (g !== gen) return;
      lines.value.push(...page.lines);
      cursor = page.next_cursor || cursor;
      complete.value = page.complete;
    }
  } catch {
    if (g !== gen || ac.signal.aborted) return;
    timer = setTimeout(() => void fetchMore(g), 2000);
    return;
  } finally {
    if (following === ac) following = undefined;
  }
  if (g === gen && !complete.value && !finishedJob.value) timer = setTimeout(() => void follow(g), 1000);
}
function stopFollowing() {
  clearTimeout(timer);
  following?.abort();
  following = undefined;
}
const finishedJob = computed(() => finished(props.job.status));
function restart() {
  stopFollowing();
  gen++;
  lines.value = [];
  cursor = undefined;
  complete.value = false;
  loaded.value = false;
  error.value = null;
  att = props.attempt;
  if (att > 0) void fetchMore(gen);
  else loaded.value = true;
}
watch(() => `${props.job.id}#${props.attempt}`, restart, { immediate: true });
// A job that finishes while we wait: read what's left once more.
watch(finishedJob, (f) => {
  if (f && !complete.value) {
    stopFollowing();
    void fetchMore(gen);
  }
});
onBeforeUnmount(() => {
  stopFollowing();
  gen++;
});

const resultStatus = (r?: string): JobStatus | undefined => (r === "success" || r === "failure" || r === "cancelled" || r === "skipped" ? r : undefined);
interface Section {
  key: string;
  title: string;
  status?: JobStatus;
  time: string;
  groups: ReturnType<typeof groups>;
  count: number;
}
const sections = computed((): Section[] => {
  const steps = (props.job.steps ?? []).filter((s) => (s.log_length ?? 0) > 0);
  const by = (from: number, to: number) => lines.value.filter((l) => l.index >= from && l.index < to);
  if (!steps.length) return lines.value.length ? [{ key: "all", title: "Log", time: "", groups: groups(lines.value), count: lines.value.length }] : [];
  const out: Section[] = [];
  let covered = 0;
  for (const [i, s] of (props.job.steps ?? []).entries()) {
    const from = s.log_index ?? 0;
    const to = from + (s.log_length ?? 0);
    if (to <= from) continue;
    const ls = by(from, to);
    covered = Math.max(covered, to);
    const st = resultStatus(s.result) ?? (s.started_at && !s.stopped_at ? "running" : undefined);
    out.push({ key: `s${s.id}`, title: s.name || `Step ${i + 1}`, ...(st ? { status: st } : {}), time: s.started_at ? duration(s.started_at, s.stopped_at) : "", groups: groups(ls), count: ls.length });
  }
  const rest = lines.value.filter((l) => l.index >= covered);
  if (rest.length) out.push({ key: "rest", title: finishedJob.value ? "Wrapping up" : "Running", ...(finishedJob.value ? {} : { status: "running" as const }), time: "", groups: groups(rest), count: rest.length });
  return out;
});
const open = reactive<Record<string, boolean>>({});
const isOpen = (s: Section) => open[s.key] ?? (s.status === "failure" || s.status === "running" || sections.value.length === 1);
const toggle = (s: Section) => (open[s.key] = !isOpen(s));
const time = (at: string) => new Date(at).toLocaleTimeString(undefined, { hour12: false });
</script>

<template>
  <section class="joblog" :aria-label="`Log of ${job.name}`">
    <ErrorState v-if="error" :error="error" />
    <Loading v-else-if="!loaded" />
    <p v-else-if="!sections.length" class="empty small">
      <template v-if="job.status === 'skipped'">This job was skipped.</template>
      <template v-else-if="job.status === 'waiting'">Waiting for the run to be approved.</template>
      <template v-else-if="job.status === 'blocked'">Waiting for {{ job.needs.join(", ") }}.</template>
      <template v-else-if="job.status === 'queued'">Waiting for a runner with {{ job.runs_on.join(", ") }}.</template>
      <template v-else-if="job.status === 'cancelled'">Cancelled before it wrote anything.</template>
      <template v-else>No output yet.</template>
    </p>
    <div v-for="s in sections" v-else :key="s.key" class="step">
      <button type="button" class="step-head" :aria-expanded="isOpen(s)" @click="toggle(s)">
        <Icon :name="isOpen(s) ? 'chevron-down' : 'chevron-right'" :size="12" />
        <Icon v-if="s.status" :name="statusIcon[s.status]" :class="statusClass[s.status]" :size="14" />
        <span class="grow">{{ s.title }}</span>
        <span class="faint small">{{ s.count }} {{ s.count === 1 ? "line" : "lines" }}<template v-if="s.time"> · {{ s.time }}</template></span>
      </button>
      <div v-if="isOpen(s)" class="lines">
        <template v-for="g in s.groups" :key="g.index">
          <details v-if="g.title !== undefined" class="group">
            <summary class="line">
              <span class="n">{{ g.index + 1 }}</span><span class="t">{{ g.title }}</span>
            </summary>
            <div v-for="l in g.lines" :key="l.index" class="line" :class="l.kind" :title="time(l.at)">
              <span class="n">{{ l.index + 1 }}</span
              ><span class="t"><span v-for="(sp, k) in l.spans" :key="k" :class="sp.cls">{{ sp.text }}</span></span>
            </div>
          </details>
          <template v-else>
            <div v-for="l in g.lines" :key="l.index" class="line" :class="l.kind" :title="time(l.at)">
              <span class="n">{{ l.index + 1 }}</span
              ><span class="t"><span v-for="(sp, k) in l.spans" :key="k" :class="sp.cls">{{ sp.text }}</span></span>
            </div>
          </template>
        </template>
      </div>
    </div>
    <p v-if="loaded && !complete && !finishedJob && sections.length" class="live small"><Icon name="dot-fill" class="text-attention running" :size="12" /> Following the log…</p>
  </section>
</template>

<style scoped>
.joblog {
  background: var(--color-log-bg, #18181b);
  color: var(--color-log-fg, #e4e4e7);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
  font-family: var(--font-mono);
  font-size: 12px;
  min-height: 120px;
}

.joblog :deep(.error-state) {
  color: var(--color-text-default);
}

.empty,
.live {
  margin: 0;
  padding: var(--space-4);
  color: #a1a1aa;
  font-family: var(--font-sans);
}

.step + .step {
  border-top: 1px solid #27272a;
}

.step-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  width: 100%;
  padding: var(--space-2) var(--space-3);
  border: 0;
  background: none;
  color: inherit;
  font: inherit;
  font-weight: var(--font-weight-semibold);
  text-align: left;
  cursor: pointer;
}

.step-head:hover {
  background: #27272a;
}

.grow {
  flex: 1;
}

.faint {
  color: #a1a1aa;
  font-weight: normal;
}

.lines {
  padding: 0 0 var(--space-2);
  overflow-x: auto;
}

.line {
  display: flex;
  min-width: max-content;
  line-height: 20px;
  white-space: pre;
}

.line:hover {
  background: #27272a;
}

.n {
  flex: none;
  width: 56px;
  padding-right: var(--space-3);
  color: #a1a1aa;
  text-align: right;
  user-select: none;
}

.group > summary {
  cursor: pointer;
  list-style: none;
}

.group > summary::-webkit-details-marker {
  display: none;
}

.group > summary .t::before {
  content: "▸ ";
  color: #a1a1aa;
}

.group[open] > summary .t::before {
  content: "▾ ";
}

.group > .line .t {
  padding-left: 14px;
}

.line.error {
  background: rgb(220 38 38 / 0.18);
  color: #fca5a5;
}

.line.warning {
  background: rgb(234 179 8 / 0.14);
  color: #fde68a;
}

.line.command .t {
  color: #93c5fd;
}

.ansi-bold {
  font-weight: bold;
}

.ansi-black {
  color: #a1a1aa;
}

.ansi-red {
  color: #f87171;
}

.ansi-green {
  color: #4ade80;
}

.ansi-yellow {
  color: #facc15;
}

.ansi-blue {
  color: #60a5fa;
}

.ansi-magenta {
  color: #e879f9;
}

.ansi-cyan {
  color: #22d3ee;
}

.ansi-white {
  color: #fafafa;
}

:deep(.running) {
  animation: pulse 1.2s ease-in-out infinite;
}

@keyframes pulse {
  50% {
    opacity: 0.35;
  }
}

@media (prefers-reduced-motion: reduce) {
  :deep(.running) {
    animation: none;
  }
}
</style>
