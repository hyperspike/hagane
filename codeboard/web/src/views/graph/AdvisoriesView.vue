<script setup lang="ts">
// Vulnerability advisories affecting the repository's dependencies
// (docs/decisions/dependency-advisories.md): each OSV advisory at the level
// it reaches, pinned, imported or reachable, worst first. Summaries are
// the advisory databases' text, shown as text.
import { computed, ref } from 'vue'
import { api, call } from '@/api/client'
import type { AdvisoryMatch, AdvisorySite } from '@/api/types'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { useGraphRef, graphQuery, graphLinkQuery, where } from '@/lib/graph'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import GraphNav from '@/components/GraphNav.vue'
import GraphPicker from '@/components/GraphPicker.vue'

type Level = 'reachable' | 'imported' | 'pinned'

const g = useGraphRef()
const { data, error, loading } = useAsync(
  () => call(api.GET('/graph/advisories', { params: { query: { ...graphQuery(g.value), limit: 500 } } })),
  () => JSON.stringify(g.value),
)
useTitle(() => (data.value ? `Advisories · ${data.value.graph.repo}@${data.value.graph.ref}` : 'Advisories'))

const levels: Level[] = ['reachable', 'imported', 'pinned']
const levelLabel: Record<Level, string> = { reachable: 'Reachable', imported: 'Imported', pinned: 'Pinned only' }
const levelHelp: Record<Level, string> = {
  reachable: 'a use resolves to a vulnerable symbol, or to dependency code that reaches one',
  imported: 'code imports or uses the dependency',
  pinned: 'a locked or declared version is affected, but no code here imports it',
}
const levelFilter = ref<Level | null>(null)
const text = ref('')

const matches = computed(() => data.value?.advisories.matches ?? [])
const counts = computed(() => {
  const c: Record<Level, number> = { reachable: 0, imported: 0, pinned: 0 }
  for (const m of matches.value) c[m.level]++
  return c
})
const shown = computed(() => {
  const t = text.value.trim().toLowerCase()
  return matches.value.filter(
    (m) =>
      (!levelFilter.value || m.level === levelFilter.value) &&
      (!t ||
        m.advisory.toLowerCase().includes(t) ||
        m.dependency.toLowerCase().includes(t) ||
        (m.aliases ?? []).some((a) => a.toLowerCase().includes(t)) ||
        (m.summary ?? '').toLowerCase().includes(t)),
  )
})
const sources = computed(() => Object.entries(data.value?.advisories.advisories_imported ?? {}).sort(([a], [b]) => a.localeCompare(b)))

function pickLevel(l: Level) {
  levelFilter.value = levelFilter.value === l ? null : l
}
function sevClass(m: AdvisoryMatch) {
  switch (m.severity) {
    case 'CRITICAL':
    case 'HIGH':
      return 'sev-high'
    case 'MODERATE':
    case 'MEDIUM':
      return 'sev-mid'
  }
  return 'sev-low'
}
const fromLabel: Record<string, string> = {
  locked: 'locked',
  required: 'go.mod',
  used: 'used (a BOM or build declaration)',
  declared: 'declared',
}
const nodeQuery = (key: string) => graphLinkQuery(g.value, { node: key })
const depQuery = (m: AdvisoryMatch) => graphLinkQuery(g.value, { node: `dep:${m.dependency}` })
/**
 * The vulnerable functions an advisory names, by package: Go's are
 * "dir::Name" in the module (golang.org/x/net/http2), RustSec's qualified
 * paths (vuln::inner::encode). A function is reached when a reaching use
 * resolves to it.
 */
function affected(m: AdvisoryMatch): { pkg: string; fns: { name: string; reached: boolean }[] }[] {
  const reached = new Set((m.reaching_uses ?? []).filter((u) => u.direct).map((u) => u.resolves_to))
  const [eco, dep] = [m.dependency.slice(0, m.dependency.indexOf(':')), m.dependency.slice(m.dependency.indexOf(':') + 1)]
  const groups = new Map<string, { name: string; reached: boolean }[]>()
  for (const s of m.vulnerable_symbols ?? []) {
    const i = s.lastIndexOf('::')
    let pkg = i < 0 ? '' : s.slice(0, i)
    const name = i < 0 ? s : s.slice(i + 2)
    if (eco === 'go') pkg = pkg === '.' || pkg === '' ? dep : `${dep}/${pkg}`
    const list = groups.get(pkg) ?? []
    list.push({ name, reached: reached.has(s) })
    groups.set(pkg, list)
  }
  return [...groups.entries()]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([pkg, fns]) => ({ pkg, fns: fns.sort((a, b) => Number(b.reached) - Number(a.reached) || a.name.localeCompare(b.name)) }))
}
// Which card's imports or uses list is open, by card key.
type Sites = 'imports' | 'uses'
const openSites = ref<Record<string, Sites | undefined>>({})
const cardKey = (m: AdvisoryMatch) => m.advisory + m.dependency + m.version
function toggleSites(m: AdvisoryMatch, which: Sites) {
  const k = cardKey(m)
  openSites.value = { ...openSites.value, [k]: openSites.value[k] === which ? undefined : which }
}
function sites(m: AdvisoryMatch): AdvisorySite[] {
  const which = openSites.value[cardKey(m)]
  return which ? (data.value?.advisories.usage?.[m.dependency]?.[which] ?? []) : []
}
const day = (iso: string) => iso.slice(0, 10)
const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`
</script>

<template>
  <h1>Vulnerability advisories</h1>
  <GraphNav :graph="data?.graph" />
  <GraphPicker />
  <p v-if="!g.scope" class="empty">Choose a scope and repository above, or pick one from <RouterLink to="/graphs">all graphs</RouterLink>.</p>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p class="hint">
      OSV advisories (CVE, GHSA, Go and RustSec) affecting the versions this repository's dependencies are at, worst first. Each is at
      the level it reaches, and says why it went no further. Summaries are the advisory databases' text.
    </p>
    <p v-if="data.advisories.note" class="notice">{{ data.advisories.note }}</p>
    <p v-if="sources.length" class="hint small">
      {{ data.advisories.dependencies_checked }} dependencies checked against advisories imported:
      <span v-for="([eco, at], i) in sources" :key="eco">{{ i ? ', ' : '' }}{{ eco }} {{ day(at) }}</span>.
    </p>

    <p v-if="!matches.length && sources.length" class="empty">No advisory affects the versions this repository's dependencies are at.</p>
    <template v-else-if="matches.length">
      <div class="adv-controls">
        <span class="adv-levels" role="group" aria-label="Filter by level">
          <button
            v-for="l in levels"
            :key="l"
            type="button"
            :class="['adv-key', l, { active: levelFilter === l }]"
            :aria-pressed="levelFilter === l"
            :disabled="!counts[l] && levelFilter !== l"
            :title="levelHelp[l]"
            @click="pickLevel(l)"
          >
            {{ levelLabel[l] }} {{ counts[l] }}
          </button>
        </span>
        <label class="adv-filter">
          <span class="visually-hidden">Filter</span>
          <input v-model="text" type="search" placeholder="Filter by id, CVE, dependency or text" />
        </label>
      </div>
      <p v-if="data.advisories.truncated" class="badge warn">Only the first 500 matches are shown.</p>
      <p v-if="!shown.length" class="empty">No match fits the filter.</p>

      <article v-for="m in shown" :key="cardKey(m)" :class="['card', 'adv', m.level]">
        <header class="adv-head">
          <span v-if="m.severity" :class="['badge', sevClass(m)]">{{ m.severity.toLowerCase() }}</span>
          <span :class="['badge', 'adv-level', m.level]" :title="levelHelp[m.level]">{{ m.level }}</span>
          <a :href="m.url" target="_blank" rel="noopener noreferrer" class="adv-id">{{ m.advisory }}</a>
          <span v-for="a in m.aliases ?? []" :key="a" class="hint adv-alias">{{ a }}</span>
          <span v-if="m.pending" class="badge warn" title="The reference tier is fetching the vulnerable packages; reload shortly">pending</span>
          <span v-if="m.unparsed" class="badge warn" title="The version could not be compared with the advisory's ranges">unparsed</span>
        </header>
        <p v-if="m.summary" class="adv-summary">{{ m.summary }}</p>
        <p class="adv-meta">
          <RouterLink :to="{ path: '/graph/node', query: depQuery(m) }"><code>{{ m.dependency }}</code></RouterLink>
          at <code>{{ m.version }}</code> <span class="hint">({{ fromLabel[m.version_from] ?? m.version_from }})</span>
          <span class="adv-sep" aria-hidden="true">·</span>
          <template v-if="m.fixed">fixed in <code>{{ m.fixed }}</code></template>
          <span v-else class="hint">no fixed version listed</span>
          <template v-if="m.imports || m.uses">
            <span class="adv-sep" aria-hidden="true">·</span>
            <button
              type="button"
              class="adv-count"
              :aria-expanded="openSites[cardKey(m)] === 'imports'"
              :disabled="!m.imports"
              @click="toggleSites(m, 'imports')"
            >{{ plural(m.imports ?? 0, 'import') }}</button>,
            <button
              type="button"
              class="adv-count"
              :aria-expanded="openSites[cardKey(m)] === 'uses'"
              :disabled="!m.uses"
              @click="toggleSites(m, 'uses')"
            >{{ plural(m.uses ?? 0, 'use') }}</button>
          </template>
        </p>
        <div v-if="openSites[cardKey(m)]" class="adv-sites">
          <ul class="adv-uses">
            <li v-for="(u, i) in sites(m)" :key="u.node + u.line + i">
              <RouterLink :to="{ path: '/graph/node', query: nodeQuery(u.node) }"><code>{{ u.node }}</code></RouterLink>
              <span class="hint"> {{ where(u.file, u.line) }}</span>
              <template v-if="u.target">
                <span class="hint"> {{ u.use }}</span> <code>{{ u.target }}</code>
                <span v-if="u.version" class="hint"> @{{ u.version }}</span>
                <span v-if="!u.resolves_to" class="hint" title="Not found in the dependency's graph (not fetched yet, or not there)"> (unresolved)</span>
              </template>
            </li>
          </ul>
          <p v-if="sites(m).length >= 50" class="hint small">The first 50 are shown.</p>
        </div>
        <p v-if="m.why_not_further" class="hint adv-why">Not {{ m.level === 'pinned' ? 'imported' : 'reachable' }}: {{ m.why_not_further }}.</p>
        <div v-if="m.reaching_uses?.length">
          <h3 class="adv-sub">Code reaching it</h3>
          <p v-if="m.via?.length" class="hint adv-via">
            Through
            <template v-for="(h, i) in m.via" :key="h.dependency">{{ i ? ' → ' : '' }}<code>{{ h.dependency }}</code><span
                v-if="h.provenance === 'inferred'" class="hint" title="Its uses were extracted against another version of the next dependency and matched by name"> (inferred)</span></template>
          </p>
          <ul class="adv-uses">
            <li v-for="u in m.reaching_uses" :key="u.node + u.line">
              <RouterLink :to="{ path: '/graph/node', query: nodeQuery(u.node) }"><code>{{ u.node }}</code></RouterLink>
              <span class="hint"> {{ where(u.file, u.line) }}</span>
              → <code>{{ u.resolves_to }}</code>
              <span v-if="u.direct" class="badge sev-high" title="The use resolves to a vulnerable symbol itself">direct</span>
            </li>
          </ul>
        </div>
        <details v-if="m.vulnerable_symbols?.length" class="adv-more adv-fns">
          <summary>{{ plural(m.vulnerable_symbols.length, 'affected function') }}</summary>
          <div v-for="grp in affected(m)" :key="grp.pkg" class="adv-pkg">
            <h4 v-if="grp.pkg" class="adv-pkg-name"><code>{{ grp.pkg }}</code> <span class="hint">{{ grp.fns.length }}</span></h4>
            <ul class="adv-fn-list">
              <li v-for="fn in grp.fns" :key="fn.name">
                <code>{{ fn.name }}</code>
                <span v-if="fn.reached" class="badge sev-high" title="Code here calls or references it directly">reached</span>
              </li>
            </ul>
          </div>
        </details>
        <details v-if="m.scores?.length" class="adv-more">
          <summary>Severity</summary>
          <p><code v-for="(s, i) in m.scores" :key="s">{{ i ? '; ' : '' }}{{ s }}</code></p>
        </details>
      </article>
    </template>
  </template>
</template>

<style scoped>
.adv-controls {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem 1.25rem;
  align-items: center;
  margin: 0.75rem 0;
}
.adv-levels {
  display: flex;
  flex-wrap: wrap;
  gap: 0.5rem;
}
.adv-key {
  font: inherit;
  font-size: 0.85em;
  min-height: 0;
  padding: 0.1rem 0.6rem;
  border-radius: 999px;
  border: 1px solid var(--line);
  background: var(--card);
  color: var(--fg);
  cursor: pointer;
}
.adv-key:disabled {
  cursor: default;
  opacity: 0.5;
}
.adv-key.reachable {
  background: var(--errbg);
  color: var(--err);
}
.adv-key.imported {
  background: var(--warnbg);
  color: var(--warn);
}
.adv-key.active {
  outline: 2px solid var(--accent);
  outline-offset: 1px;
}
.adv-filter {
  flex: 1 1 16rem;
  max-width: 28rem;
}
.adv-filter input {
  width: 100%;
}
.adv {
  border-left: 4px solid var(--line);
  overflow-wrap: anywhere;
}
.adv.reachable {
  border-left-color: var(--err);
}
.adv.imported {
  border-left-color: var(--warn);
}
.adv-head {
  display: flex;
  flex-wrap: wrap;
  gap: 0.35rem 0.6rem;
  align-items: center;
}
.adv-id {
  font-weight: 650;
}
.adv-alias {
  font-size: 0.85rem;
}
.adv-meta {
  margin: 0.5rem 0;
  font-size: 0.92rem;
}
.adv-meta code {
  font-size: 0.9em;
}
.adv-sep {
  color: var(--muted);
  margin: 0 0.35rem;
}
.adv-summary {
  margin: 0.5rem 0;
}
.adv-why {
  font-size: 0.9rem;
}
.adv-sub {
  font-size: 0.95rem;
  margin: 0.75rem 0 0.25rem;
}
.adv-uses {
  padding-left: 1.1rem;
  margin: 0.25rem 0;
}
.adv-uses li {
  margin: 0.2rem 0;
}
.adv-more {
  margin-top: 0.5rem;
  font-size: 0.9rem;
}
.adv-more summary {
  cursor: pointer;
  color: var(--muted);
}
.adv-count {
  font: inherit;
  min-height: 0;
  padding: 0;
  border: 0;
  background: none;
  color: var(--accent);
  text-decoration: underline;
  text-underline-offset: 2px;
  cursor: pointer;
}
.adv-count:disabled {
  color: var(--muted);
  text-decoration: none;
  cursor: default;
}
.adv-count[aria-expanded='true'] {
  font-weight: 650;
}
.adv-sites {
  margin: 0 0 0.5rem;
  font-size: 0.92rem;
}
.adv-pkg-name {
  font-size: 0.9rem;
  font-weight: 600;
  margin: 0.5rem 0 0.15rem;
}
.adv-fn-list {
  columns: 16rem auto;
  column-gap: 1.5rem;
  padding-left: 1.1rem;
  margin: 0.15rem 0 0.4rem;
}
.adv-fn-list li {
  break-inside: avoid;
  margin: 0.1rem 0;
}
.badge.sev-high,
.badge.adv-level.reachable {
  background: var(--errbg);
  color: var(--err);
  border-color: var(--err);
}
.badge.sev-mid,
.badge.adv-level.imported {
  background: var(--warnbg);
  color: var(--warn);
  border-color: var(--warn);
}
.visually-hidden {
  position: absolute;
  width: 1px;
  height: 1px;
  overflow: hidden;
  clip: rect(0 0 0 0);
  white-space: nowrap;
}
</style>
