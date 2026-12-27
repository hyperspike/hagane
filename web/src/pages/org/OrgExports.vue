<script setup lang="ts">
// Org settings › Export: the whole org as an archive to take away (#12),
// in Hagane's own format. Owners start one; it is written in the
// background, kept 7 days, and every download is audited.
import { computed, onUnmounted, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { ExportInclude, OrgExport } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import ExportImports from "@/components/settings/ExportImports.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import RelTime from "@/components/RelTime.vue";
import { bytes } from "@/lib/format";
import { exportState, exportProgress, partURL } from "@/lib/exports";
import { call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { usePaged } from "@/lib/paged";

const { login } = useOrg();
const list = (cursor?: string) => call(api.GET("/orgs/{org}/exports", { params: { path: { org: login.value }, query: cursor ? { cursor } : {} } }));
const exports = usePaged(login, list);
// The first page again, in place: progress without the list flickering.
async function refresh() {
  try {
    const p = await list();
    exports.items = p.items;
    exports.next = p.next_cursor ?? undefined;
  } catch {
    // The next look tries again.
  }
}

const extras: { key: ExportInclude; label: string; hint: string }[] = [
  { key: "runs", label: "Actions runs and their logs", hint: "Every run kept, with each job's log." },
  { key: "artifacts", label: "Actions artifacts", hint: "The files runs kept, until they expire." },
  { key: "packages", label: "Packages", hint: "The registry's images: every manifest and layer." },
];
const include = reactive<Record<ExportInclude, boolean>>({ runs: false, artifacts: false, packages: false });
const busy = ref(false);
const error = ref("");
const confirming = ref("");

async function start() {
  busy.value = true;
  error.value = "";
  try {
    const body = { include: extras.filter((e) => include[e.key]).map((e) => e.key) };
    await call(api.POST("/orgs/{org}/exports", { params: { path: { org: login.value } }, body }));
    refresh();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

async function remove(x: OrgExport) {
  if (confirming.value !== x.id) {
    confirming.value = x.id;
    return;
  }
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/orgs/{org}/exports/{export_id}", { params: { path: { org: login.value, export_id: x.id } } }));
    confirming.value = "";
    refresh();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

// While one is being written, look again every few seconds.
const working = computed(() => exports.items.some((x) => x.state === "queued" || x.state === "running"));
let timer: ReturnType<typeof setInterval> | undefined;
watch(
  working,
  (w) => {
    clearInterval(timer);
    timer = w ? setInterval(() => refresh(), 5000) : undefined;
  },
  { immediate: true },
);
onUnmounted(() => clearInterval(timer));
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h-section">Export</h2>
      <p class="muted small intro">
        Everything the organization has, in one archive you can read without Hagane: its people and teams, every repository with its history and Git LFS files,
        issues and pull requests, releases, projects, channels, security findings, settings and the audit log. Secrets go by name only. It is kept for 7 days,
        and each download is recorded in the audit log.
      </p>
    </div>
    <section class="box start">
      <fieldset class="extras" :disabled="busy || working">
        <legend class="small strong">Also include, which can be large</legend>
        <label v-for="e in extras" :key="e.key" class="check">
          <input v-model="include[e.key]" type="checkbox" />
          <span>{{ e.label }} <span class="secondary small">{{ e.hint }}</span></span>
        </label>
      </fieldset>
      <button type="button" class="btn btn-primary" :disabled="busy || working" @click="start"><Icon name="archive" />Export the organization</button>
      <p v-if="working" class="small secondary">An export is being written. Another can start once it finishes.</p>
      <p v-if="error" class="text-danger small">{{ error }}</p>
    </section>
    <ErrorState v-if="exports.error" :error="exports.error" />
    <Loading v-else-if="exports.loading" />
    <p v-else-if="!exports.items.length" class="box box-empty">The organization hasn't been exported yet.</p>
    <ul v-else class="box list">
      <li v-for="x in exports.items" :key="x.id" class="box-row">
        <div class="row-head">
          <p>
            <span class="strong">{{ exportState(x) }}</span>
            <template v-if="x.include.length"> · with {{ x.include.join(", ") }}</template>
            <template v-if="x.state === 'running'"> · {{ exportProgress(x) }}</template>
          </p>
          <button v-if="x.state !== 'deleted'" type="button" class="btn btn-small" :class="{ 'btn-danger': confirming === x.id }" :disabled="busy" @click="remove(x)">
            <Icon name="trash" />{{ confirming === x.id ? "Delete it" : x.state === "running" || x.state === "queued" ? "Stop" : "Delete" }}
          </button>
        </div>
        <p class="small secondary">
          By {{ x.requested_by?.login ?? "someone since deleted" }} <RelTime :at="x.created_at" /><template v-if="x.bytes"> · {{ bytes(x.bytes) }}</template
          ><template v-if="x.expires_at && x.state === 'finished'"> · kept until <RelTime :at="x.expires_at" /></template>
        </p>
        <p v-if="x.error" class="small text-danger">{{ x.error }}</p>
        <ul v-if="x.parts.length" class="parts">
          <li v-for="p in x.parts" :key="p.n">
            <a :href="partURL(login, x.id, p.n)" class="small" download><Icon name="download" :size="12" /> Part {{ p.n }} of {{ x.parts.length }}</a>
            <span class="small secondary"> · {{ bytes(p.size) }} · <code class="sum" :title="p.sha256">SHA-256 {{ p.sha256.slice(0, 12) }}…</code></span>
          </li>
        </ul>
      </li>
      <LoadMore v-if="exports.next" :loading="exports.loadingMore" @more="exports.more" />
    </ul>
    <ExportImports :org="login" />
  </div>
</template>

<style scoped>
.intro,
.box-row p {
  margin: var(--space-1) 0 0;
}

.start {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-4);
}

.start p {
  margin: 0;
}

.extras {
  border: 0;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.check {
  display: flex;
  gap: var(--space-2);
  align-items: baseline;
}

.box-row {
  display: block;
}

.row-head {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: var(--space-3);
}

.list,
.parts {
  list-style: none;
  margin: 0;
  padding: 0;
}

.parts {
  margin-top: var(--space-2);
}

.sum {
  font-size: inherit;
}
</style>
