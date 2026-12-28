<script setup lang="ts">
// One check run: how it went, its output (rendered on the server), and its
// annotations by file, each a link to its lines at the commit checked.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import type { CheckAnnotation } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import { levelClass, levelIcon, levelWords, percent, reportFormat, runState, runWords, safeTarget, stateClass, stateIcon, testWords } from "@/lib/checks";
import { shortSha } from "@/lib/format";
import { blobLink, commitLink, param, runLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const { ref: repoRef, repo } = useRepo();
const id = computed(() => param(route.params.id));
const path = computed(() => ({ ...repoRef.value, check_run_id: id.value }));
const run = useLoad(
  () => [repoRef.value, id.value],
  () => call(api.GET("/repos/{owner}/{repo}/check-runs/{check_run_id}", { params: { path: path.value, query: { render: "html" } } })),
);
// Up to 1000 annotations, a page of 100 at a time.
const annotations = useLoad(
  () => [repoRef.value, id.value],
  async () => {
    const out: CheckAnnotation[] = [];
    let cursor: string | undefined;
    for (let i = 0; i < 10; i++) {
      const page = await call(api.GET("/repos/{owner}/{repo}/check-runs/{check_run_id}/annotations", {
        params: { path: path.value, query: { limit: 100, ...(cursor ? { cursor } : {}) } },
      }));
      out.push(...page.items);
      if (!page.next_cursor) break;
      cursor = page.next_cursor;
    }
    return out;
  },
);
// Its test and coverage reports.
const reports = useLoad(
  () => [repoRef.value, id.value],
  () => call(api.GET("/repos/{owner}/{repo}/check-runs/{check_run_id}/reports", { params: { path: path.value } })),
);
// Asking its creator to run it again: an event its webhooks and on:
// check_run workflows get. An Actions job's is rerun from its run's page.
const canAsk = computed(() => !!repo.data?.viewer_permissions?.includes("repo.statuses.write") && !run.data?.workflow_job);
const asking = ref(false);
const asked = ref("");
const askError = ref("");
async function rerequest() {
  asking.value = true;
  asked.value = askError.value = "";
  try {
    await done(api.POST("/repos/{owner}/{repo}/check-runs/{check_run_id}/rerequest", { params: { path: path.value } }));
    asked.value = run.data?.creator ? `Asked ${run.data.creator.login} to run it again.` : "Asked for it again.";
  } catch (e) {
    askError.value = failure(e);
  } finally {
    asking.value = false;
  }
}
/** The annotations by file, the run's own (no file) first. */
const byFile = computed(() => {
  const m = new Map<string, CheckAnnotation[]>();
  for (const a of annotations.data ?? []) m.set(a.path, [...(m.get(a.path) ?? []), a]);
  return [...m.entries()].sort(([a], [b]) => (a === "" ? -1 : b === "" ? 1 : a.localeCompare(b)));
});
const lines = (a: CheckAnnotation) => (a.start_line ? (a.end_line > a.start_line ? `lines ${a.start_line}–${a.end_line}` : `line ${a.start_line}`) : "");
const counts = computed(() => {
  const c = run.data?.annotations;
  if (!c) return "";
  return [[c.failure, "failure"], [c.warning, "warning"], [c.notice, "notice"]].filter(([n]) => n).map(([n, w]) => `${n} ${w}${n === 1 ? "" : "s"}`).join(", ");
});
</script>

<template>
  <div class="container page stack">
    <ErrorState v-if="run.error" :error="run.error" />
    <Loading v-else-if="!run.data" />
    <template v-else>
      <section class="box">
        <div class="box-header head">
          <h1 class="title">
            <Icon :name="stateIcon[runState(run.data)]" :class="stateClass[runState(run.data)]" :label="runWords(run.data)" />
            {{ run.data.name }}
          </h1>
          <span class="tag tag-outline">{{ runWords(run.data) }}</span>
          <button v-if="canAsk" type="button" class="btn btn-small" :disabled="asking" @click="rerequest">Run again</button>
        </div>
        <div class="box-body meta stack-xs">
          <p v-if="run.data.title" class="strong">{{ run.data.title }}</p>
          <p class="secondary small">
            On <RouterLink :to="commitLink(repoRef, run.data.head_sha)" class="sha">{{ shortSha(run.data.head_sha) }}</RouterLink>
            <template v-if="run.data.creator"> · by {{ run.data.creator.login }}</template>
            <template v-if="run.data.started_at"> · started <RelTime :at="run.data.started_at" /></template>
            <template v-if="run.data.completed_at"> · finished <RelTime :at="run.data.completed_at" /></template>
            <template v-if="counts"> · {{ counts }}</template>
          </p>
          <p v-if="askError" class="text-danger" role="alert">{{ askError }}</p>
          <p v-if="asked" class="small" role="status"><Icon name="check" class="text-success" /> {{ asked }}</p>
          <p class="links">
            <RouterLink v-if="run.data.workflow_job" :to="runLink(repoRef, run.data.workflow_job.run_number, run.data.workflow_job.job_id)">
              The job's log
            </RouterLink>
            <a v-if="safeTarget(run.data.details_url)" :href="safeTarget(run.data.details_url)" target="_blank" rel="noopener noreferrer">
              Details<span class="sr-only"> (opens in a new tab)</span>
            </a>
          </p>
        </div>
      </section>

      <section v-if="run.data.summary_html || run.data.text_html" class="box" aria-labelledby="cr-out">
        <h2 id="cr-out" class="box-header h">Output</h2>
        <div class="box-body markdown">
          <SafeHtml v-if="run.data.summary_html" :html="run.data.summary_html" />
          <SafeHtml v-if="run.data.text_html" :html="run.data.text_html" />
        </div>
      </section>

      <section v-if="reports.data?.items.length" class="box" aria-labelledby="cr-rep">
        <h2 id="cr-rep" class="box-header h">Reports</h2>
        <ul class="list">
          <li v-for="rep in reports.data.items" :key="rep.id" class="box-row report">
            <span class="tag tag-outline">{{ reportFormat[rep.format] ?? rep.format }}</span>
            <span v-if="rep.tests">{{ testWords(rep.tests) }}<span class="secondary"> in {{ rep.tests.seconds.toFixed(1) }} s</span></span>
            <span v-else>
              {{ percent(rep.coverage?.covered ?? 0, rep.coverage?.lines ?? 0) }} of lines covered
              <span class="secondary">({{ rep.coverage?.covered ?? 0 }} of {{ rep.coverage?.lines ?? 0 }})</span>
            </span>
            <span v-if="rep.truncated" class="secondary small">· more than was kept</span>
            <span class="spacer" />
            <RelTime :at="rep.created_at" class="secondary small" />
          </li>
        </ul>
      </section>

      <section class="box" aria-labelledby="cr-ann">
        <h2 id="cr-ann" class="box-header h">Annotations</h2>
        <ErrorState v-if="annotations.error" :error="annotations.error" />
        <Loading v-else-if="!annotations.data" />
        <p v-else-if="!annotations.data.length" class="box-body secondary">None.</p>
        <div v-for="[file, as] in byFile" v-else :key="file" class="file">
          <h3 class="box-row file-h">
            <RouterLink v-if="file" :to="blobLink(repoRef, run.data.head_sha, file)" class="mono">{{ file }}</RouterLink>
            <span v-else class="secondary">The check as a whole</span>
          </h3>
          <ul class="list">
            <li v-for="a in as" :key="a.id" class="box-row ann">
              <Icon :name="levelIcon[a.annotation_level]" :class="levelClass[a.annotation_level]" :label="levelWords[a.annotation_level]" />
              <div class="ann-body stack-xs">
                <p>
                  <span v-if="a.title" class="strong">{{ a.title }} </span>
                  <RouterLink v-if="file && a.start_line" :to="blobLink(repoRef, run.data.head_sha, file, a.start_line)" class="small">
                    {{ lines(a) }}
                  </RouterLink>
                </p>
                <pre class="message">{{ a.message }}</pre>
                <details v-if="a.raw_details">
                  <summary class="small secondary">Details</summary>
                  <pre class="message">{{ a.raw_details }}</pre>
                </details>
              </div>
            </li>
          </ul>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.report {
  display: flex;
  gap: var(--space-2);
  align-items: baseline;
  flex-wrap: wrap;
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
}

.title {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-size: var(--font-size-h3);
  margin: 0;
}

.links {
  display: flex;
  gap: var(--space-3);
}

.file-h {
  font-size: var(--font-size-sm);
  margin: 0;
  background: var(--color-surface-box-header);
}

.ann {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
}

.ann-body {
  min-width: 0;
  flex: 1;
}

.message {
  white-space: pre-wrap;
  word-break: break-word;
  margin: 0;
  font-family: var(--font-mono);
  font-size: var(--font-size-sm);
}
</style>
