<script setup lang="ts">
// An audit log, newest first: who did what to which resource, when, and
// for whom or with whose approval; each record opens to its details.
// Filters live in the URL so a view can be shared; the export downloads
// what they select, oldest first.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import type { AuditEvent } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { resourceParts, type AuditFilter, type AuditScope } from "@/lib/auditScope";
import { usePaged } from "@/lib/paged";

const props = defineProps<{ scope: AuditScope; withOrg?: boolean }>();
const route = useRoute();
const router = useRouter();
const KEYS = ["org", "actor", "event", "resource", "run", "since", "until"] as const;
const filter = computed<AuditFilter>(() => {
  const f: AuditFilter = {};
  for (const k of KEYS) if (typeof route.query[k] === "string" && route.query[k]) f[k] = route.query[k] as string;
  return f;
});
// The form edits a copy; the dates as the browser's local time.
const toLocal = (iso?: string) => {
  if (!iso) return "";
  const d = new Date(iso);
  return new Date(d.getTime() - d.getTimezoneOffset() * 60000).toISOString().slice(0, 16);
};
const form = reactive({ org: "", actor: "", event: "", resource: "", run: "", since: "", until: "" });
watch(filter, (f) => Object.assign(form, { org: f.org ?? "", actor: f.actor ?? "", event: f.event ?? "", resource: f.resource ?? "", run: f.run ?? "", since: toLocal(f.since), until: toLocal(f.until) }), { immediate: true });
function apply() {
  const q: Record<string, string> = {};
  for (const k of ["org", "actor", "event", "resource", "run"] as const) if (form[k].trim()) q[k] = form[k].trim();
  if (form.since) q.since = new Date(form.since).toISOString();
  if (form.until) q.until = new Date(form.until).toISOString();
  void router.replace({ query: q });
}
const clear = () => void router.replace({ query: {} });
const narrow = (k: (typeof KEYS)[number], v: string) => void router.replace({ query: { ...route.query, [k]: v } });
const filtered = computed(() => Object.keys(filter.value).length > 0);

const log = usePaged(
  () => `${props.scope.name}?${JSON.stringify(filter.value)}`,
  (cursor) => props.scope.list(filter.value, cursor),
);
const open = ref<number | null>(null);
const when = (at: string) => new Date(at).toLocaleString(undefined, { dateStyle: "medium", timeStyle: "medium" });
const kindWords: Record<string, string> = { bot: "bot", agent: "agent", operator: "operator", deploy_key: "deploy key" };
const detail = (e: AuditEvent) => (e.detail && Object.keys(e.detail).length ? JSON.stringify(e.detail, null, 2) : "");

const exporting = ref("");
const exportError = ref("");
async function download(format: "jsonl" | "csv") {
  exporting.value = format;
  exportError.value = "";
  try {
    const b = await props.scope.export(filter.value, format);
    const url = URL.createObjectURL(b);
    const a = document.createElement("a");
    a.href = url;
    a.download = `audit-${props.scope.name}.${format}`;
    document.body.append(a);
    a.click();
    a.remove();
    setTimeout(() => URL.revokeObjectURL(url), 10_000);
  } catch (e) {
    exportError.value = e instanceof Error ? e.message : String(e);
  } finally {
    exporting.value = "";
  }
}
</script>

<template>
  <div class="stack">
    <form class="box" aria-label="Filter the audit log" @submit.prevent="apply">
      <div class="pad grid">
        <div v-if="withOrg" class="field">
          <label for="au-org">Organization</label>
          <input id="au-org" v-model="form.org" class="input mono" placeholder="login" autocomplete="off" spellcheck="false" />
        </div>
        <div class="field">
          <label for="au-actor">Actor</label>
          <input id="au-actor" v-model="form.actor" class="input mono" placeholder="login" autocomplete="off" spellcheck="false" />
        </div>
        <div class="field">
          <label for="au-event">Event</label>
          <input id="au-event" v-model="form.event" class="input mono" placeholder="team. or team.created" autocomplete="off" spellcheck="false" />
        </div>
        <div class="field">
          <label for="au-resource">Resource</label>
          <input id="au-resource" v-model="form.resource" class="input mono" placeholder="repo:…" autocomplete="off" spellcheck="false" />
        </div>
        <div class="field">
          <label for="au-run">Run</label>
          <input id="au-run" v-model="form.run" class="input mono" autocomplete="off" spellcheck="false" />
        </div>
        <div class="field">
          <label for="au-since">From</label>
          <input id="au-since" v-model="form.since" type="datetime-local" class="input" />
        </div>
        <div class="field">
          <label for="au-until">Before</label>
          <input id="au-until" v-model="form.until" type="datetime-local" class="input" />
        </div>
      </div>
      <div class="pad actions">
        <button type="submit" class="btn btn-primary">Filter</button>
        <button v-if="filtered" type="button" class="btn" @click="clear">Clear</button>
        <span class="spacer" />
        <span class="small secondary">Download, oldest first:</span>
        <button type="button" class="btn btn-small" :disabled="!!exporting" @click="download('jsonl')"><Icon name="download" />JSON lines</button>
        <button type="button" class="btn btn-small" :disabled="!!exporting" @click="download('csv')"><Icon name="download" />CSV</button>
      </div>
      <p v-if="exportError" class="pad text-danger err" role="alert">{{ exportError }}</p>
    </form>

    <section class="box" aria-labelledby="au-h">
      <h2 id="au-h" class="box-header h">Records<span v-if="filtered" class="secondary small"> (filtered)</span></h2>
      <ErrorState v-if="log.error" :error="log.error" />
      <Loading v-else-if="log.loading" />
      <p v-else-if="!log.items.length" class="box-empty">{{ filtered ? "No records match." : "No records yet." }}</p>
      <ol v-else class="list">
        <li v-for="e in log.items" :key="e.seq" class="record">
          <button type="button" class="row" :aria-expanded="open === e.seq" @click="open = open === e.seq ? null : e.seq">
            <Icon :name="open === e.seq ? 'chevron-down' : 'chevron-right'" :size="12" class="muted" />
            <span class="mono event">{{ e.event }}</span>
            <span class="who">
              <strong>{{ e.actor || "—" }}</strong
              >{{ " " }}<span v-if="kindWords[e.actor_kind]" class="tag tag-outline">{{ kindWords[e.actor_kind] }}</span
              ><span v-if="e.on_behalf_of" class="secondary small"> for {{ e.on_behalf_of }}</span
              ><span v-if="e.approved_by" class="secondary small">, approved by {{ e.approved_by }}</span>
            </span>
            <span class="mono small secondary res ellipsis">{{ e.resource }}</span>
            <time class="small secondary" :datetime="e.at">{{ when(e.at) }}</time>
          </button>
          <div v-if="open === e.seq" class="details">
            <dl class="small">
              <dt>Operation</dt>
              <dd class="mono">{{ e.operation }}</dd>
              <template v-if="e.org"
                ><dt>Organization</dt>
                <dd>{{ e.org }} <button v-if="withOrg" type="button" class="link-button" @click="narrow('org', e.org)">only this</button></dd></template
              >
              <template v-if="e.resource">
                <dt>Resource</dt>
                <dd>
                  <span class="mono">{{ resourceParts(e.resource)[0] }}: {{ resourceParts(e.resource)[1] }}</span>
                  <button type="button" class="link-button" @click="narrow('resource', e.resource)">only this</button>
                </dd>
              </template>
              <template v-if="e.run"><dt>Run</dt><dd><span class="mono">{{ e.run }}</span> <button type="button" class="link-button" @click="narrow('run', e.run)">only this</button></dd></template>
              <dt>Actor</dt>
              <dd>{{ e.actor }} ({{ e.actor_kind }}) <button type="button" class="link-button" @click="narrow('actor', e.actor)">only this</button></dd>
              <template v-if="e.source_ip"><dt>From</dt><dd class="mono">{{ e.source_ip }}</dd></template>
              <template v-if="e.user_agent"><dt>Client</dt><dd class="mono ua">{{ e.user_agent }}</dd></template>
              <dt>Record</dt>
              <dd class="mono">#{{ e.seq }} · {{ e.hash.slice(0, 16) }}…</dd>
            </dl>
            <pre v-if="detail(e)" class="small mono body">{{ detail(e) }}</pre>
          </div>
        </li>
      </ol>
      <LoadMore v-if="log.next" :loading="log.loadingMore" @more="log.more" />
    </section>
  </div>
</template>

<style scoped>
.pad {
  padding: var(--space-3) var(--space-4);
}

.err {
  margin: 0;
}

.grid {
  display: grid;
  grid-template-columns: repeat(3, minmax(0, 1fr));
  gap: var(--space-3);
}

.actions {
  display: flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-2);
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.record + .record {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row {
  display: grid;
  grid-template-columns: 12px minmax(140px, 1fr) minmax(0, 2fr) minmax(0, 1fr) auto;
  align-items: center;
  gap: var(--space-3);
  width: 100%;
  padding: var(--space-2) var(--space-4);
  border: 0;
  background: none;
  color: var(--color-text-default);
  text-align: left;
  cursor: pointer;
}

.row:hover {
  background: var(--color-surface-inset);
}

.event {
  font-size: var(--font-size-small);
}

.who {
  min-width: 0;
}

.details {
  padding: 0 var(--space-4) var(--space-3) calc(var(--space-4) + 12px + var(--space-3));
}

dl {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 2px var(--space-3);
  margin: 0;
}

dt {
  color: var(--color-text-secondary);
}

dd {
  margin: 0;
  min-width: 0;
  word-break: break-all;
}

.link-button {
  margin-left: var(--space-2);
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}

.link-button:hover {
  text-decoration: underline;
}

.body {
  margin: var(--space-2) 0 0;
  padding: var(--space-2);
  overflow-x: auto;
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

@media (max-width: 767.98px) {
  .grid {
    grid-template-columns: 1fr;
  }

  .row {
    grid-template-columns: 12px 1fr;
  }

  .res,
  .row time {
    grid-column: 2;
  }
}
</style>
