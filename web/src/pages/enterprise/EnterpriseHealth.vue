<script setup lang="ts">
// Enterprise settings › Health: the cell as the answering process sees it
// (getEnterpriseHealth): its database, gitdb and the services it uses, its
// workers and queues, runners, storage, counts and recent errors. Workers
// and errors are that process's own; the processes list names the others.
import { computed, onBeforeUnmount, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { bytes } from "@/lib/format";
import { STATE_LABEL } from "@/lib/licence";
import { call, useLoad } from "@/lib/load";
import { CATEGORY_LABEL } from "@/lib/storage";

const { slug } = useEnterprise();
const tick = ref(0);
const health = useLoad(
  () => `${slug.value}/${tick.value}`,
  () => call(api.GET("/enterprises/{enterprise}/health", { params: { path: { enterprise: slug.value } } })),
);
// Read again every 30 seconds while the page is open.
const timer = window.setInterval(() => tick.value++, 30_000);
onBeforeUnmount(() => window.clearInterval(timer));

const SERVICE: Record<string, string> = { gitdb: "gitdb", valkey: "Valkey", s3: "Blob store (S3)", graph: "Code graph database" };
const QUEUE: Record<string, string> = { webhook_deliveries: "Webhook deliveries", actions_jobs: "Actions jobs", emails: "Email" };
const total = computed(() => (health.data?.storage ?? []).reduce((n, c) => n + c.bytes, 0));
const db = computed(() => health.data?.database);
const behind = computed(() => !!db.value?.migration_applied && db.value.migration_applied < db.value.migration_built);
const secs = (s: number) => (s < 60 ? `${Math.round(s)} s` : s < 3600 ? `${Math.round(s / 60)} min` : `${(s / 3600).toFixed(1)} h`);
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Health</h2>
      <p class="secondary small intro">How this Hagane server is doing, read every 30 seconds. Workers and errors are those of the process that answered.</p>
    </div>
    <ErrorState v-if="health.error && !health.data" :error="health.error" />
    <Loading v-else-if="!health.data" />
    <template v-else>
      <section class="box" aria-labelledby="eh-ver">
        <h3 id="eh-ver" class="box-header hh">Version and licence</h3>
        <dl class="pad facts">
          <dt>Release</dt>
          <dd>
            <span class="mono">{{ health.data.release }}</span>
            <span v-if="health.data.revision" class="mono secondary"> ({{ health.data.revision }})</span>
          </dd>
          <dt>Answered by</dt>
          <dd class="mono">{{ health.data.process }}</dd>
          <dt>Licence</dt>
          <dd>
            {{ STATE_LABEL[health.data.licence.state] }}<template v-if="health.data.licence.customer">, {{ health.data.licence.customer }}</template>
            <span v-if="health.data.licence.read_only" class="text-danger"> · read-only</span>
          </dd>
        </dl>
        <table v-if="health.data.processes.length" class="table">
          <thead>
            <tr><th scope="col">Process</th><th scope="col">Kind</th><th scope="col">Release</th><th scope="col">Started</th><th scope="col">Seen</th></tr>
          </thead>
          <tbody>
            <tr v-for="p in health.data.processes" :key="p.id">
              <td class="mono">{{ p.host }}</td>
              <td>{{ p.kind }}</td>
              <td class="mono">{{ p.release }}<span v-if="db && p.schema !== db.migration_built" class="text-attention"> · migrations {{ p.schema }}</span></td>
              <td><RelTime :at="p.started_at" /></td>
              <td><RelTime :at="p.seen_at" /></td>
            </tr>
          </tbody>
        </table>
      </section>

      <section v-if="db" class="box" aria-labelledby="eh-db">
        <h3 id="eh-db" class="box-header hh">
          Database <span :class="db.up ? 'text-success' : 'text-danger'">{{ db.up ? "up" : "down" }}</span>
        </h3>
        <p v-if="db.error" class="pad text-danger" role="alert">{{ db.error }}</p>
        <dl class="pad facts">
          <template v-if="db.size_bytes !== undefined">
            <dt>Size</dt>
            <dd>{{ bytes(db.size_bytes) }}</dd>
          </template>
          <template v-if="db.connections !== undefined">
            <dt>Connections</dt>
            <dd>{{ db.connections }} of {{ db.max_connections }}<template v-if="db.long_transactions">, {{ db.long_transactions }} open over a minute</template></dd>
          </template>
          <template v-if="db.pool">
            <dt>This process's pool</dt>
            <dd>{{ db.pool.acquired }} in use, {{ db.pool.idle }} idle, at most {{ db.pool.max }}</dd>
          </template>
          <dt>Standbys</dt>
          <dd>
            <template v-if="db.standbys">{{ db.standbys }}<template v-if="db.standby_lag_seconds !== undefined">, at most {{ secs(db.standby_lag_seconds) }} behind</template></template>
            <template v-else>None seen</template>
          </dd>
          <dt>Migrations</dt>
          <dd>
            {{ db.migration_applied ?? "unknown" }} applied, {{ db.migration_built }} in this release
            <span v-if="behind" class="text-danger"> · the database is behind</span>
          </dd>
          <template v-if="db.postgres_version">
            <dt>PostgreSQL</dt>
            <dd>{{ Math.floor(db.postgres_version / 10000) }}.{{ db.postgres_version % 10000 }}</dd>
          </template>
        </dl>
      </section>

      <section class="box" aria-labelledby="eh-svc">
        <h3 id="eh-svc" class="box-header hh">Services</h3>
        <table class="table">
          <tbody>
            <tr v-for="s in health.data.services" :key="s.name">
              <th scope="row">{{ SERVICE[s.name] ?? s.name }}</th>
              <td>
                <span v-if="!s.configured" class="secondary">Not used</span>
                <span v-else :class="s.up ? 'text-success' : 'text-danger'">{{ s.up ? "up" : "down" }}</span>
                <span v-if="s.latency_ms !== undefined" class="secondary small"> · {{ s.latency_ms.toFixed(1) }} ms</span>
              </td>
              <td class="small">
                <span v-if="s.error" class="text-danger">{{ s.error }}</span>
                <span v-else class="secondary">{{ s.detail }}</span>
              </td>
            </tr>
          </tbody>
        </table>
        <p v-if="health.data.gitdb.configured && !health.data.gitdb.nodes_reported" class="pad small secondary">
          gitdb doesn't report its nodes or quorum to Hagane yet; its own metrics have them.
        </p>
        <p v-if="health.data.gitdb.read_only" class="pad text-danger">gitdb is read-only: {{ health.data.gitdb.read_only_reason }}</p>
      </section>

      <section class="box" aria-labelledby="eh-q">
        <h3 id="eh-q" class="box-header hh">Queues and runners</h3>
        <table class="table">
          <thead>
            <tr><th scope="col">Queue</th><th scope="col" class="num">Waiting</th><th scope="col" class="num">Oldest</th></tr>
          </thead>
          <tbody>
            <tr v-for="q in health.data.queues" :key="q.queue + q.class">
              <td>{{ QUEUE[q.queue] ?? q.queue }}<span v-if="q.class" class="mono secondary"> {{ q.class }}</span></td>
              <td class="num">{{ q.waiting }}</td>
              <td class="num">{{ q.waiting ? secs(q.oldest_seconds) : "" }}</td>
            </tr>
          </tbody>
        </table>
        <table class="table">
          <thead>
            <tr><th scope="col">Runner kind</th><th scope="col" class="num">Online</th><th scope="col" class="num">Registered</th></tr>
          </thead>
          <tbody>
            <tr v-for="r in health.data.runners" :key="r.class">
              <td class="mono">{{ r.class }}</td>
              <td class="num">{{ r.online }}</td>
              <td class="num">{{ r.registered }}</td>
            </tr>
          </tbody>
        </table>
      </section>

      <section class="box" aria-labelledby="eh-w">
        <h3 id="eh-w" class="box-header hh">Workers</h3>
        <p v-if="!health.data.workers.length" class="box-empty">No worker has run in this process yet.</p>
        <table v-else class="table">
          <thead>
            <tr><th scope="col">Worker</th><th scope="col" class="num">Passes</th><th scope="col" class="num">Failed</th><th scope="col">Last good</th><th scope="col">Last error</th></tr>
          </thead>
          <tbody>
            <tr v-for="w in health.data.workers" :key="w.name">
              <td class="mono">{{ w.name }}</td>
              <td class="num">{{ w.runs }}</td>
              <td class="num" :class="{ 'text-danger': w.failures }">{{ w.failures }}</td>
              <td><RelTime v-if="w.last_success_at" :at="w.last_success_at" /></td>
              <td class="small">
                <template v-if="w.last_error_at"><RelTime :at="w.last_error_at" />: <span class="mono">{{ w.last_error }}</span></template>
              </td>
            </tr>
          </tbody>
        </table>
      </section>

      <section class="box" aria-labelledby="eh-c">
        <h3 id="eh-c" class="box-header hh">Counts and storage</h3>
        <dl class="pad facts">
          <dt>People</dt>
          <dd>{{ health.data.counts.users }}</dd>
          <dt>Bots and agents</dt>
          <dd>{{ health.data.counts.bots }} bots, {{ health.data.counts.agents }} agents</dd>
          <dt>Organizations</dt>
          <dd>{{ health.data.counts.orgs }}</dd>
          <dt>Repositories</dt>
          <dd>{{ health.data.counts.repos }}<template v-if="health.data.counts.deleted_repos">, and {{ health.data.counts.deleted_repos }} deleted, still restorable</template></dd>
          <dt>Stored</dt>
          <dd>{{ bytes(total) }}</dd>
        </dl>
        <table class="table">
          <tbody>
            <tr v-for="c in health.data.storage" :key="c.category">
              <td>{{ CATEGORY_LABEL[c.category] }}</td>
              <td class="num">{{ bytes(c.bytes) }}</td>
            </tr>
          </tbody>
        </table>
      </section>

      <section class="box" aria-labelledby="eh-e">
        <h3 id="eh-e" class="box-header hh">Recent errors</h3>
        <p v-if="!health.data.errors.length" class="box-empty">None since this process started.</p>
        <ul v-else class="errors">
          <li v-for="(e, i) in health.data.errors" :key="i" class="small">
            <RelTime :at="e.at" /> · <span v-if="e.worker" class="mono">{{ e.worker }}</span> {{ e.message }}
            <div v-if="e.error" class="mono secondary">{{ e.error }}</div>
          </li>
        </ul>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-1) var(--space-3);
  margin: 0;
}

.facts dt {
  color: var(--color-text-secondary);
}

.facts dd {
  margin: 0;
}

.table {
  width: 100%;
  border-collapse: collapse;
}

.table th,
.table td {
  padding: var(--space-1) var(--space-3);
  border-top: var(--border-width) solid var(--color-border-subtle);
  text-align: left;
}

.table .num {
  text-align: right;
  font-variant-numeric: tabular-nums;
}

.errors {
  list-style: none;
  margin: 0;
  padding: var(--space-2) var(--space-3);
  display: grid;
  gap: var(--space-2);
  max-height: 24rem;
  overflow: auto;
}

.errors .mono {
  word-break: break-word;
}
</style>
