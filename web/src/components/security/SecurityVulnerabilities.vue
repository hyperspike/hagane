<script setup lang="ts">
// The security overview's vulnerabilities (docs/design/security-overview.md):
// every repo's dependency, code scanning and secret alerts the viewer may
// read, counted, over time, by repo, and listed worst first. The sweep
// copies them from the code graph and gitdb, so they're as fresh as its
// last read, which the summary says.
import { computed, reactive, ref, watch } from "vue";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { useLoad } from "@/lib/load";
import { usePaged } from "@/lib/paged";
import { scopeKey, type SecurityScope } from "@/lib/securityCalls";
import { listVulnerabilities, vulnerabilitySummary } from "@/lib/vulnerabilityCalls";
import type { VulnQuery } from "@/lib/vulnQuery";

type Alert = components["schemas"]["VulnerabilityAlert"];

const props = defineProps<{ scope: SecurityScope }>();

const DAYS = 30;
const f = reactive<Required<Pick<VulnQuery, "kind" | "severity" | "reachable" | "repo">> & { state: NonNullable<VulnQuery["state"]>; age: string }>({
  kind: "",
  severity: "",
  state: "open",
  reachable: "",
  repo: "",
  age: "",
});
// The repo box filters once it's left, not on every key.
const repoInput = ref("");
watch(
  () => props.scope,
  () => {
    repoInput.value = "";
    f.repo = "";
  },
);

const query = computed<VulnQuery>(() => {
  const q: VulnQuery = { kind: f.kind, severity: f.severity, state: f.state, reachable: f.reachable, repo: f.repo };
  const [dir, days] = f.age.split(":");
  if (dir === "older") q.minAge = Number(days);
  if (dir === "newer") q.maxAge = Number(days);
  return q;
});
const key = computed(() => `${scopeKey(props.scope)}#vulns#${JSON.stringify(query.value)}`);
const summary = useLoad(key, () => vulnerabilitySummary(props.scope, query.value, DAYS));
const alerts = usePaged(key, (cursor) => listVulnerabilities(props.scope, query.value, cursor));

const stateWord = computed(() => (f.state === "all" ? "" : f.state));
const severities = ["critical", "high", "medium", "low", "unknown"] as const;
const kinds: Record<Alert["kind"], string> = { dependency: "Dependencies", code: "Code scanning", secret: "Secrets" };
const kindOne: Record<Alert["kind"], string> = { dependency: "Dependency", code: "Code scanning", secret: "Secret" };
const severityClass = (s: string) => (s === "critical" || s === "high" ? "text-danger" : s === "medium" ? "text-attention" : "muted");
const kindIcon = (k: Alert["kind"]) => (k === "dependency" ? "package" : k === "secret" ? "lock" : "code");

function repoParts(full: string) {
  const [owner, repo] = full.split("/");
  return { owner: owner ?? "", repo: repo ?? "" };
}
function where(a: Alert) {
  const p = repoParts(a.repo);
  if (a.kind === "secret") return { name: "settings-secret-scanning", params: p };
  if (a.kind === "code") return { name: "graph-findings", params: p, query: a.ref ? { ref: a.ref } : {} };
  return { name: "graph", params: p };
}

// The trend: one series, bars from a shared baseline, each saying its day
// and count on hover.
const trend = computed(() => summary.data?.trend ?? []);
const H = 64;
const BW = 8;
const GAP = 2;
const trendMax = computed(() => Math.max(1, ...trend.value.map((d) => d.open)));
const barH = (n: number) => (n ? Math.max(2, (n / trendMax.value) * (H - 2)) : 0);
const trendLabel = computed(() => {
  const t = trend.value;
  if (!t.length) return "";
  return `Open alerts each day: ${t[0]!.open} on ${t[0]!.day}, ${t[t.length - 1]!.open} on ${t[t.length - 1]!.day}, at most ${trendMax.value}`;
});
</script>

<template>
  <div class="stack">
    <section class="box" aria-labelledby="sv-h">
      <header class="box-header head">
        <h3 id="sv-h" class="h">Vulnerabilities</h3>
        <p v-if="summary.data" class="small secondary fresh">
          <template v-if="summary.data.synced_at">Read <RelTime :at="summary.data.synced_at" /></template>
          <template v-if="summary.data.unread_repos"> · {{ plural(summary.data.unread_repos, "repository") }} not read yet</template>
        </p>
      </header>
      <div class="filters pad" role="group" aria-label="Filters">
        <select v-model="f.kind" class="input" aria-label="Kind">
          <option value="">Every kind</option>
          <option value="dependency">Dependencies</option>
          <option value="code">Code scanning</option>
          <option value="secret">Secrets</option>
        </select>
        <select v-model="f.severity" class="input" aria-label="Severity">
          <option value="">Every severity</option>
          <option v-for="s in severities" :key="s" :value="s">{{ s }}</option>
        </select>
        <select v-model="f.state" class="input" aria-label="State">
          <option value="open">Open</option>
          <option value="fixed">Fixed</option>
          <option value="dismissed">Dismissed</option>
          <option value="all">Every state</option>
        </select>
        <select v-model="f.reachable" class="input" aria-label="Reachability">
          <option value="">Reachable or not</option>
          <option value="true">Reachable dependencies</option>
          <option value="false">Unreached dependencies</option>
        </select>
        <select v-model="f.age" class="input" aria-label="Age">
          <option value="">Any age</option>
          <option value="newer:7">Seen this week</option>
          <option value="older:30">Older than 30 days</option>
          <option value="older:90">Older than 90 days</option>
        </select>
        <input
          v-model="repoInput"
          class="input"
          maxlength="140"
          :placeholder="scope.kind === 'enterprise' ? 'org/repository' : 'Repository'"
          aria-label="Repository"
          @change="f.repo = repoInput.trim()"
          @keydown.enter="f.repo = repoInput.trim()"
        />
      </div>
      <ErrorState v-if="summary.error" :error="summary.error" />
      <Loading v-else-if="summary.loading" />
      <template v-else-if="summary.data">
        <div class="tiles pad">
          <div class="tile">
            <span class="num">{{ summary.data.total }}</span>
            <span class="small secondary">{{ stateWord || "all" }} in {{ plural(summary.data.repos, "repository") }}</span>
          </div>
          <div v-for="s in severities.slice(0, 4)" :key="s" class="tile">
            <span class="num">{{ summary.data.by_severity[s] }}</span>
            <span class="small" :class="severityClass(s)"><Icon name="alert" /> {{ s }}</span>
          </div>
          <div class="tile">
            <span class="num">{{ summary.data.reachable }}</span>
            <span class="small secondary">reachable</span>
          </div>
        </div>
        <p class="small secondary pad kinds">
          <span v-for="(label, k) in kinds" :key="k"><Icon :name="kindIcon(k)" /> {{ label }}: {{ summary.data.by_kind[k] }}</span>
        </p>
        <div v-if="trend.length" class="pad">
          <p class="small secondary label">Open each day, the last {{ DAYS }} days</p>
          <svg class="bars" :viewBox="`0 0 ${trend.length * (BW + GAP)} ${H}`" :height="H" preserveAspectRatio="none" role="img" :aria-label="trendLabel">
            <line :x1="0" :x2="trend.length * (BW + GAP)" :y1="H - 0.5" :y2="H - 0.5" class="base" />
            <g v-for="(d, i) in trend" :key="d.day">
              <rect class="hit" :x="i * (BW + GAP)" y="0" :width="BW + GAP" :height="H"><title>{{ d.open }} open, {{ d.day }}</title></rect>
              <rect v-if="d.open" class="bar" :x="i * (BW + GAP) + GAP / 2" :y="H - barH(d.open)" :width="BW" :height="barH(d.open)" rx="1.5"><title>{{ d.open }} open, {{ d.day }}</title></rect>
            </g>
          </svg>
        </div>
        <table v-if="summary.data.top_repos.length" class="top">
          <caption class="small secondary">Repositories with the most</caption>
          <thead>
            <tr>
              <th scope="col">Repository</th>
              <th scope="col" class="n">Alerts</th>
              <th scope="col" class="n">Critical</th>
              <th scope="col" class="n">High</th>
              <th scope="col" class="n">Medium</th>
              <th scope="col" class="n">Low</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in summary.data.top_repos" :key="r.repo">
              <td>
                <button type="button" class="link-button" @click="(repoInput = scope.kind === 'enterprise' ? r.repo : repoParts(r.repo).repo), (f.repo = repoInput)">
                  {{ r.repo }}
                </button>
              </td>
              <td class="n">{{ r.n }}</td>
              <td class="n">{{ r.by_severity.critical }}</td>
              <td class="n">{{ r.by_severity.high }}</td>
              <td class="n">{{ r.by_severity.medium }}</td>
              <td class="n">{{ r.by_severity.low }}</td>
            </tr>
          </tbody>
        </table>
      </template>
    </section>

    <section class="box" aria-labelledby="sva-h">
      <header class="box-header head">
        <h3 id="sva-h" class="h">Alerts</h3>
      </header>
      <ErrorState v-if="alerts.error" :error="alerts.error" />
      <Loading v-else-if="alerts.loading" />
      <p v-else-if="!alerts.items.length" class="box-empty">No {{ stateWord }} alerts in the repositories you can see.</p>
      <ul v-else class="list">
        <li v-for="a in alerts.items" :key="a.id" class="box-row alert">
          <Icon :name="kindIcon(a.kind)" :class="severityClass(a.severity)" :label="kindOne[a.kind]" />
          <div class="grow stack-tight">
            <p>
              <RouterLink :to="where(a)"><strong>{{ a.title }}</strong></RouterLink>
              <span class="tag tag-outline small here" :class="severityClass(a.severity)">{{ a.severity }}</span>
              <span v-if="a.reachable" class="tag tag-outline small here text-danger">reachable</span>
              <span v-else-if="a.level" class="tag tag-outline small here">{{ a.level }}</span>
              <span v-if="a.state !== 'open'" class="tag tag-outline small here">{{ a.state }}</span>
            </p>
            <p v-if="a.summary" class="small summary">{{ a.summary }}</p>
            <p class="small secondary">
              {{ a.repo }}<template v-if="a.location"> · <span class="mono">{{ a.location }}</span></template><template v-if="a.fixed_in"> · fixed in {{ a.fixed_in }}</template><template v-if="a.tool"> · {{ a.tool }}</template><template v-if="a.aliases?.length"> · {{ a.aliases.join(", ") }}</template>
              · found <RelTime :at="a.first_seen_at" /><template v-if="a.closed_at"> · {{ a.state }} <RelTime :at="a.closed_at" /></template>
            </p>
          </div>
        </li>
      </ul>
      <LoadMore v-if="alerts.next" :loading="alerts.loadingMore" @more="alerts.more()" />
    </section>
  </div>
</template>

<style scoped>
.head {
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.fresh {
  margin: 0;
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4) 0;
}

.filters {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.tiles {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-4);
}

.tile {
  display: flex;
  flex-direction: column;
  min-width: 5rem;
}

.num {
  font-size: var(--font-size-h3);
  font-weight: 600;
  font-variant-numeric: tabular-nums;
}

.kinds {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-4);
}

.label {
  margin: 0 0 var(--space-1);
}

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

.top {
  width: calc(100% - 2 * var(--space-4));
  margin: var(--space-3) var(--space-4) var(--space-4);
  border-collapse: collapse;
}

.top caption {
  text-align: left;
  padding-bottom: var(--space-1);
}

.top th,
.top td {
  padding: var(--space-1) var(--space-2);
  border-bottom: 1px solid var(--color-border-muted);
  text-align: left;
}

.top .n {
  text-align: right;
  font-variant-numeric: tabular-nums;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.alert {
  align-items: flex-start;
}

.alert p {
  margin: 0;
}

.summary {
  overflow-wrap: anywhere;
}

.grow {
  flex: 1;
  min-width: 0;
}

.stack-tight {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.here {
  margin-left: var(--space-2);
}

.text-attention {
  color: var(--color-attention-text);
}

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}
</style>
