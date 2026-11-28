<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ago } from '@/lib/format'
import { loadGraphList, reposOf } from '@/lib/graphList'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

useTitle(() => 'Code graphs')
const route = useRoute()
const { data, error, loading } = useAsync(() => loadGraphList(), () => 'graphs')
const only = computed(() => qs(route.query.scope))
const scopes = computed(() => (data.value?.scopes ?? []).filter((s) => !only.value || s.scope.path === only.value))
const link = (scope: string, repo: string, ref: string, page = 'report') => ({ path: `/graph/${page}`, query: { scope, repo, ref } })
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
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </section>
  </template>
</template>
