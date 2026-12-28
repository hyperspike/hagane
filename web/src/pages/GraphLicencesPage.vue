<script setup lang="ts">
// The licences of a branch's dependencies (getGraphLicences), as its code
// graph knows them, checked against the enterprise's and the org's licence
// policies: a count per licence, and each dependency version with what was
// decided and why, filtered by action. Downloadable as CSV or JSON
// (exportGraphLicences).
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { LicenceAction, LicenceDependency } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import GraphEmpty from "@/components/graph/GraphEmpty.vue";
import GraphNav from "@/components/graph/GraphNav.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { formatCount, isNoGraph } from "@/lib/graph";
import { useGraphRef } from "@/lib/graphref";
import { call, useLoad } from "@/lib/load";

const { repoRef, repo, gitRef } = useGraphRef();
const report = useLoad(
  () => [repoRef.value, gitRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/graph/licences", { params: { path: repoRef.value, query: { ref: gitRef.value } } })),
);
const r = computed(() => report.data);
type Filter = "" | LicenceAction | "unknown";
const filter = ref<Filter>("");
const licence = ref<string | null>(null);
const shown = computed<LicenceDependency[]>(() =>
  (r.value?.dependencies ?? []).filter(
    (d) =>
      (filter.value === "" || (filter.value === "unknown" ? !d.licence : d.decision.action === filter.value)) &&
      (licence.value === null || d.licence === licence.value),
  ),
);
const href = (format: "csv" | "json") => {
  const q = new URLSearchParams({ format });
  if (gitRef.value) q.set("ref", gitRef.value);
  return `/api/ui/repos/${encodeURIComponent(repoRef.value.owner)}/${encodeURIComponent(repoRef.value.repo)}/graph/licences/export?${q}`;
};
const actionClass: Record<LicenceAction, string> = { allow: "text-success", review: "text-attention", deny: "text-danger" };
const actionLabel: Record<LicenceAction, string> = { allow: "Allowed", review: "For review", deny: "Denied" };
const where = (d: LicenceDependency) => (d.manifests.length ? d.manifests.join(", ") : d.via.length ? `via ${d.via.join(" › ")}` : "");
</script>

<template>
  <div class="container page stack">
    <GraphNav :repo="repoRef" :git-ref="gitRef" :default-branch="repo.data?.default_branch" page="licences" />
    <GraphEmpty v-if="isNoGraph(report.error)" :branch="gitRef" />
    <ErrorState v-else-if="report.error" :error="report.error" />
    <Loading v-else-if="report.loading && !r" />
    <template v-else-if="r">
      <section class="box" aria-labelledby="lic-s-h">
        <header class="box-header">
          <Icon name="package-dependents" class="secondary" />
          <h2 id="lic-s-h" class="h">Dependency licences on {{ r.ref }}</h2>
          <span class="spacer" />
          <a :href="href('csv')" class="btn btn-small" download><Icon name="download" />CSV</a>
          <a :href="href('json')" class="btn btn-small" download><Icon name="download" />JSON</a>
        </header>
        <div class="pad stack-sm">
          <p v-if="!r.policies.length" class="small secondary">
            No licence policy applies to this repository, so everything is allowed. An organization's owners set one in its settings.
          </p>
          <p v-else class="small secondary">
            Checked against {{ r.policies.map((p) => (p.level === "enterprise" ? `the enterprise's policy (${p.name})` : `${p.name}'s policy`)).join(" and ") }}; the
            stricter wins.
          </p>
          <p class="summary">
            <button type="button" class="link-button" :aria-pressed="filter === ''" @click="filter = ''">{{ formatCount(r.summary.dependencies) }} dependency versions</button>:
            <button type="button" class="link-button text-danger" :aria-pressed="filter === 'deny'" @click="filter = 'deny'">{{ formatCount(r.summary.denied) }} denied</button>,
            <button type="button" class="link-button text-attention" :aria-pressed="filter === 'review'" @click="filter = 'review'">{{ formatCount(r.summary.review) }} for review</button>,
            <button type="button" class="link-button" :aria-pressed="filter === 'allow'" @click="filter = 'allow'">{{ formatCount(r.summary.allowed) }} allowed</button>;
            <button type="button" class="link-button" :aria-pressed="filter === 'unknown'" @click="filter = 'unknown'">{{ formatCount(r.summary.unknown) }} not known</button>.
          </p>
          <p class="small secondary">
            Licences are those the versions declare, read from the packages Hagane has fetched for the dependency graphs. One not fetched, or not declared in SPDX
            terms, isn't known.
          </p>
        </div>
      </section>
      <div class="columns">
        <section class="box" aria-labelledby="lic-d-h">
          <header class="box-header">
            <h2 id="lic-d-h" class="h">Dependencies</h2>
            <span class="counter">{{ formatCount(shown.length) }}</span>
            <button v-if="filter || licence !== null" type="button" class="link-button small" @click="(filter = ''), (licence = null)">Clear filters</button>
          </header>
          <div v-if="!shown.length" class="box-empty">No dependencies {{ filter || licence !== null ? "match" : "on this branch" }}.</div>
          <ul v-else class="list">
            <li v-for="d in shown" :key="`${d.dependency}@${d.version}`" class="box-row dep">
              <div class="dep-head">
                <span class="mono">{{ d.dependency }}</span><span v-if="d.version" class="mono secondary">@{{ d.version }}</span>
                <span class="spacer" />
                <span class="mono small">{{ d.licence || "not known" }}</span>
                <span class="small action" :class="actionClass[d.decision.action]">{{ actionLabel[d.decision.action] }}</span>
              </div>
              <p class="small secondary">
                {{ d.decision.reason }}
                <template v-if="where(d)"> · {{ where(d) }}</template>
                <template v-if="d.scope !== 'required'"> · {{ d.scope === "optional" ? "development or build only" : "excluded (ships no code)" }}</template>
              </p>
            </li>
          </ul>
        </section>
        <section v-if="r.licences.length" class="box" aria-labelledby="lic-c-h">
          <header class="box-header"><h2 id="lic-c-h" class="h">By licence</h2></header>
          <ul class="list">
            <li v-for="c in r.licences" :key="c.licence" class="box-row count-row">
              <button type="button" class="link-button mono small" :aria-pressed="licence === c.licence" @click="licence = licence === c.licence ? null : c.licence">
                {{ c.licence || "not known" }}
              </button>
              <span class="spacer" />
              <span class="small" :class="actionClass[c.action]">{{ actionLabel[c.action] }}</span>
              <span class="counter">{{ c.dependencies }}</span>
            </li>
          </ul>
        </section>
      </div>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.pad p {
  margin: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.columns {
  display: grid;
  grid-template-columns: minmax(0, 3fr) minmax(14rem, 1fr);
  gap: var(--space-4);
  align-items: start;
}

@media (max-width: 900px) {
  .columns {
    grid-template-columns: minmax(0, 1fr);
  }
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.dep p {
  margin: var(--space-1) 0 0;
}

.dep-head,
.count-row {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  flex-wrap: wrap;
}

.action {
  min-width: 5.5rem;
  text-align: right;
}

.spacer {
  flex: 1;
}
</style>
