<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute } from 'vue-router'
import { api, call, ApiError, toApiError } from '@/api/client'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ago } from '@/lib/format'
import { flash } from '@/lib/flash'
import { loadGraphList, reposOf } from '@/lib/graphList'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

useTitle(() => 'Code graphs')
const route = useRoute()
// Always fetched afresh: loadGraphList otherwise keeps the list from the
// page's first load, so heads synced since would never show here.
const { data, error, loading, reload } = useAsync(() => loadGraphList(true), () => 'graphs')
const only = computed(() => qs(route.query.scope))
const scopes = computed(() => (data.value?.scopes ?? []).filter((s) => !only.value || s.scope.path === only.value))
const link = (scope: string, repo: string, ref: string, page = 'report') => ({ path: `/graph/${page}`, query: { scope, repo, ref } })

// Dropping a graph: the maintainer names what to drop, then types the
// repository's name to confirm it.
interface Drop {
  scope: string
  repo: string
  ref: string // '' drops every branch
}
const drop = ref<Drop | null>(null)
const confirmText = ref('')
const busy = ref(false)
const dropError = ref<ApiError | null>(null)
const dropKey = (d: Drop | null) => (d ? `${d.scope}\n${d.repo}\n${d.ref}` : '')
function ask(d: Drop) {
  drop.value = d
  confirmText.value = ''
  dropError.value = null
}
function cancel() {
  drop.value = null
}
async function confirmDrop() {
  const d = drop.value
  if (!d || busy.value || confirmText.value !== d.repo) return
  busy.value = true
  dropError.value = null
  try {
    const r = await call(api.POST('/graphs/drop', { body: d.ref ? { scope: d.scope, repo: d.repo, ref: d.ref } : { scope: d.scope, repo: d.repo } }))
    const what = r.refs.length === 1 ? `the ${r.refs[0]} graph` : `${r.refs.length} branch graphs`
    flash.messages = [{ kind: 'ok', text: `Dropped ${what} of ${r.repo} (${r.nodes_deleted} nodes). A client that syncs it again brings it back.` }]
    flash.keep = false
    drop.value = null
    await reload()
  } catch (e) {
    dropError.value = e instanceof ApiError ? e : toApiError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <h1>Code graphs</h1>
  <p>Each repository branch that a Codeboard client syncs has a code graph: its files, symbols and the edges between them. Pick a branch to see its report, explore it, or compare it with another branch.</p>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p v-if="only"><RouterLink to="/graphs">Show graphs in every scope</RouterLink></p>
    <p v-if="!scopes.length" class="empty">No code graphs yet. Graphs appear here once a Codeboard client syncs a repository into a scope you can browse.</p>
    <section v-for="s in scopes" :key="s.scope.id">
      <h2><RouterLink :to="`/s/${s.scope.path}`">{{ s.scope.name }}</RouterLink> <code class="path">{{ s.scope.path }}</code></h2>
      <div v-for="[repo, graphs] in reposOf(data, s.scope.path)" :key="repo" class="card">
        <h3><code>{{ repo }}</code></h3>
        <table>
          <thead><tr><th scope="col">Branch</th><th scope="col">Commit</th><th scope="col">Updated</th><th scope="col"><span class="sr">Pages</span></th></tr></thead>
          <tbody>
            <tr v-for="g in graphs" :key="g.id">
              <td><RouterLink :to="link(s.scope.path, repo, g.ref)"><code>{{ g.ref }}</code></RouterLink> <span v-if="g.analytics_pending" class="badge warn">analytics pending</span></td>
              <td><code>{{ g.head_commit?.slice(0, 12) ?? '' }}</code></td>
              <td>{{ ago(g.updated_at) }}</td>
              <td class="links">
                <RouterLink :to="link(s.scope.path, repo, g.ref, 'explore')">Explore</RouterLink>
                · <RouterLink :to="{ path: '/graph/impact', query: { scope: s.scope.path, repo, head: g.ref } }">Impact</RouterLink>
                · <RouterLink :to="link(s.scope.path, repo, g.ref, 'export')">Export</RouterLink>
                <template v-if="s.can_drop">
                  · <button type="button" class="link" :aria-label="`Drop the ${g.ref} graph of ${repo}`" @click="ask({ scope: s.scope.path, repo, ref: g.ref })">Drop</button>
                </template>
              </td>
            </tr>
          </tbody>
        </table>
        <p v-if="s.can_drop && graphs.length > 1 && dropKey(drop) !== dropKey({ scope: s.scope.path, repo, ref: '' })">
          <button type="button" @click="ask({ scope: s.scope.path, repo, ref: '' })">Drop every branch of {{ repo }}</button>
        </p>
        <form v-if="drop && drop.scope === s.scope.path && drop.repo === repo" class="stack drop-confirm" @submit.prevent="confirmDrop">
          <p class="notice">
            <template v-if="drop.ref">Drop the <code>{{ drop.ref }}</code> graph of <code>{{ repo }}</code>?</template>
            <template v-else>Drop the graphs of <strong>every branch</strong> of <code>{{ repo }}</code>?</template>
            Its files, symbols, edges and layout are deleted for everyone in this scope; the ingest history is kept.
            A Codeboard client that syncs this repository again brings the graph back.
          </p>
          <label :for="`drop-${s.scope.id}-${repo}`">Type <code>{{ repo }}</code> to confirm</label>
          <input :id="`drop-${s.scope.id}-${repo}`" v-model="confirmText" autocomplete="off" spellcheck="false">
          <ErrorBanner :error="dropError" />
          <p>
            <button class="primary" type="submit" :disabled="busy || confirmText !== repo">Drop</button>
            <button type="button" :disabled="busy" @click="cancel">Cancel</button>
          </p>
        </form>
      </div>
    </section>
  </template>
</template>
