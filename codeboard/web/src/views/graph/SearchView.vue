<script setup lang="ts">
// Code search across one repository or every repository of a scope: names
// (typo-tolerant), meaning (symbol embeddings) or text (stored source).
import { computed, reactive, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, ApiError, toApiError } from '@/api/client'
import type { Graph, GrepMatch, NodeView } from '@/api/types'
import { qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { where } from '@/lib/graph'
import { loadGraphList, graphListRef, reposOf } from '@/lib/graphList'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

type Mode = 'names' | 'meaning' | 'text'

/** Searching every repository of a scope asks each one; at most this many. */
const MAX_REPOS = 10
const LIMIT = 50

interface RepoResult {
  repo: string
  graph?: Graph
  nodes?: NodeView[]
  matches?: GrepMatch[]
  files?: number
  capped?: boolean
  error?: ApiError
}

const route = useRoute()
const router = useRouter()
const list = graphListRef()
const listError = ref<ApiError | null>(null)
loadGraphList().catch((e: unknown) => (listError.value = toApiError(e)))

const asMode = (v: string): Mode => (v === 'meaning' || v === 'text' ? v : 'names')
const form = reactive({ scope: '', repo: '', ref: '', q: '', mode: 'names' as Mode, regex: false, caseSensitive: false, path: '', names: false })
watch(
  () => route.fullPath,
  () => {
    const r = route.query
    Object.assign(form, {
      scope: qs(r.scope), repo: qs(r.repo), ref: qs(r.ref), q: qs(r.q), mode: asMode(qs(r.mode)),
      regex: qs(r.regex) === '1', caseSensitive: qs(r.case) === '1', path: qs(r.path), names: qs(r.names) === '1',
    })
  },
  { immediate: true },
)
useTitle(() => (form.q ? `Code search: ${form.q}` : 'Code search'))

// The scope defaults to the only one with graphs.
watch(list, (l) => {
  if (!form.scope && l?.scopes.length === 1) form.scope = l.scopes[0]?.scope.path ?? ''
}, { immediate: true })
const repos = computed(() => reposOf(list.value, form.scope))
const branches = computed(() => (form.repo ? repos.value.get(form.repo) ?? [] : []))

function submit() {
  const query: Record<string, string> = { scope: form.scope, q: form.q.trim() }
  if (form.mode !== 'names') query.mode = form.mode
  if (form.repo) query.repo = form.repo
  if (form.repo && form.ref) query.ref = form.ref
  if (form.mode === 'text' && form.regex) query.regex = '1'
  if (form.mode === 'text' && form.caseSensitive) query.case = '1'
  if (form.mode === 'meaning' && form.names) query.names = '1'
  if (form.mode !== 'meaning' && form.path.trim()) query.path = form.path.trim()
  router.push({ path: '/graph/search', query })
}

const results = shallowRef<RepoResult[] | null>(null)
const skipped = ref(0)
const loading = ref(false)
let seq = 0

async function searchRepo(scope: string, repo: string, ref: string, q: string, mode: Mode, regex: boolean, cs: boolean, path: string, names: boolean): Promise<RepoResult> {
  const target = { scope, repo, ...(ref ? { ref } : {}) }
  try {
    if (mode === 'text') {
      const r = await call(api.GET('/graph/grep', { params: { query: { ...target, pattern: q, limit: LIMIT,
        ...(regex ? { regex: true } : {}), ...(cs ? { case_sensitive: true } : {}), ...(path ? { path_prefix: path } : {}) } } }))
      return { repo, graph: r.graph, matches: r.result.matches, files: r.result.files, capped: !!r.result.capped }
    }
    const r = await call(api.GET('/graph/nodes', { params: { query: { ...target, q, limit: LIMIT,
      ...(mode === 'meaning' ? { semantic: true, ...(names ? { names: true } : {}) } : {}), ...(mode === 'names' && path ? { path_prefix: path } : {}) } } }))
    return { repo, graph: r.graph, nodes: r.nodes }
  } catch (e) {
    return { repo, error: e instanceof ApiError ? e : toApiError(e) }
  }
}

// Runs whenever the route names a search and the graph list is loaded.
watch(
  [() => route.fullPath, list],
  async () => {
    const r = route.query
    const q = qs(r.q).trim()
    const scope = qs(r.scope)
    if (!q || !scope || !list.value) {
      results.value = null
      return
    }
    const one = qs(r.repo)
    const all = [...reposOf(list.value, scope).keys()]
    const targets = one ? [one] : all.slice(0, MAX_REPOS)
    skipped.value = one ? 0 : Math.max(0, all.length - MAX_REPOS)
    const my = ++seq
    loading.value = true
    const out = await Promise.all(targets.map((repo) =>
      searchRepo(scope, repo, one ? qs(r.ref) : '', q, asMode(qs(r.mode)), qs(r.regex) === '1', qs(r.case) === '1', qs(r.path), qs(r.names) === '1')))
    if (my !== seq) return
    results.value = out
    loading.value = false
  },
  { immediate: true },
)

const total = computed(() => (results.value ?? []).reduce((n, r) => n + (r.nodes?.length ?? r.matches?.length ?? 0), 0))
const nodeLink = (scope: string, g: Graph | undefined, repo: string, key: string) =>
  ({ path: '/graph/node', query: { scope, repo, ...(g ? { ref: g.ref } : {}), node: key } })
const shown = computed(() => qs(route.query.scope))
</script>

<template>
  <h1>Code search</h1>
  <p>Find code in the graphs you can browse: declarations by name, tolerating typos; by meaning, over symbol embeddings; or lines of stored source.</p>
  <ErrorBanner :error="listError" />
  <form v-if="list" class="filters" role="search" @submit.prevent="submit">
    <label for="cs-q">Search for
      <input id="cs-q" v-model="form.q" type="search" required maxlength="500" :placeholder="form.mode === 'text' ? 'text or pattern' : form.mode === 'meaning' ? 'what the code does' : 'name, key or path'">
    </label>
    <fieldset>
      <legend>Match</legend>
      <label class="check"><input v-model="form.mode" type="radio" value="names"> Names</label>
      <label class="check"><input v-model="form.mode" type="radio" value="meaning"> Meaning</label>
      <label class="check"><input v-model="form.mode" type="radio" value="text"> Text</label>
    </fieldset>
    <label for="cs-scope">Scope
      <select id="cs-scope" v-model="form.scope" required @change="form.repo = ''; form.ref = ''">
        <option v-if="!form.scope" value="">Choose…</option>
        <option v-for="s in list.scopes" :key="s.scope.id" :value="s.scope.path">{{ s.scope.path }}</option>
      </select>
    </label>
    <label for="cs-repo">Repository
      <select id="cs-repo" v-model="form.repo" @change="form.ref = ''">
        <option value="">All repositories</option>
        <option v-for="r in repos.keys()" :key="r" :value="r">{{ r }}</option>
      </select>
    </label>
    <label v-if="form.repo" for="cs-ref">Branch
      <select id="cs-ref" v-model="form.ref">
        <option value="">Default</option>
        <option v-for="b in branches" :key="b.id" :value="b.ref">{{ b.ref }}</option>
      </select>
    </label>
    <label v-if="form.mode !== 'meaning'" for="cs-path">Under path <input id="cs-path" v-model="form.path" placeholder="internal/" maxlength="500"></label>
    <label v-if="form.mode === 'meaning'" class="check" title="For queries that name part of the answer, such as 'Ingest validates edges'"><input v-model="form.names" type="checkbox"> Also match names</label>
    <template v-if="form.mode === 'text'">
      <label class="check"><input v-model="form.regex" type="checkbox"> Regular expression</label>
      <label class="check"><input v-model="form.caseSensitive" type="checkbox"> Match case</label>
    </template>
    <button class="primary" type="submit">Search</button>
  </form>
  <Loading :loading="loading" />
  <template v-if="results && !loading">
    <p class="hint" role="status">
      {{ total }} result{{ total === 1 ? '' : 's' }} in {{ results.length }} repositor{{ results.length === 1 ? 'y' : 'ies' }}.
      <template v-if="skipped"> {{ skipped }} more repositor{{ skipped === 1 ? 'y was' : 'ies were' }} not searched; choose one to search it.</template>
    </p>
    <section v-for="r in results" :key="r.repo" class="card search-repo">
      <h2><code>{{ r.repo }}</code><template v-if="r.graph"> <span class="hint">@ {{ r.graph.ref }}</span></template></h2>
      <ErrorBanner v-if="r.error" :error="r.error" />
      <template v-else-if="r.nodes">
        <p v-if="!r.nodes.length" class="empty">No declarations matched.</p>
        <table v-else>
          <thead><tr><th scope="col">Name</th><th scope="col">Kind</th><th scope="col">Where</th><th scope="col">Similarity</th></tr></thead>
          <tbody>
            <tr v-for="n in r.nodes" :key="n.key">
              <td><RouterLink :to="nodeLink(shown, r.graph, r.repo, n.key)"><code>{{ n.qualified_name || n.name }}</code></RouterLink></td>
              <td>{{ n.kind }}</td>
              <td><code>{{ where(n.file, n.start_line) }}</code></td>
              <td>{{ n.similarity?.toFixed(2) ?? '' }}</td>
            </tr>
          </tbody>
        </table>
      </template>
      <template v-else-if="r.matches">
        <p v-if="!r.matches.length" class="empty">No lines matched.</p>
        <table v-else>
          <thead><tr><th scope="col">Where</th><th scope="col">Line</th><th scope="col">In</th></tr></thead>
          <tbody>
            <tr v-for="m in r.matches" :key="m.file + ':' + m.line">
              <td><code>{{ where(m.file, m.line) }}</code></td>
              <td><code class="grep-line">{{ m.text }}</code></td>
              <td><RouterLink v-if="m.node" :to="nodeLink(shown, r.graph, r.repo, m.node)"><code>{{ m.node.split('::').pop() }}</code></RouterLink>
                <RouterLink v-else :to="nodeLink(shown, r.graph, r.repo, m.file)">file</RouterLink></td>
            </tr>
          </tbody>
        </table>
        <p v-if="r.capped" class="hint">More lines matched than are shown; narrow the pattern or the path.</p>
      </template>
    </section>
  </template>
</template>
