<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { api, call, q } from '@/api/client'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { useGraphRef } from '@/lib/graph'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import GraphNav from '@/components/GraphNav.vue'
import GraphPicker from '@/components/GraphPicker.vue'
import NodeTable from '@/components/NodeTable.vue'
import ImpactDetails from '@/components/ImpactDetails.vue'
import BranchPair from './BranchPair.vue'

useTitle(() => 'Pull request impact')
const route = useRoute()
const g = useGraphRef()
const head = computed(() => qs(route.query.head))
const { data, error, loading } = useAsync(async () => {
  if (!g.value.scope || !head.value) return undefined
  return call(api.GET('/graph/impact', { params: { query: q({ scope: g.value.scope, repo: g.value.repo, head: head.value, base: qs(route.query.base) }) } }))
})
</script>

<template>
  <h1>Pull request impact</h1>
  <GraphNav :graph="data?.head ?? data?.base" />
  <GraphPicker :with-ref="false" />
  <p>Pick a pull request's branch and the branch it merges into, to see what the change touches, what depends on it, and which tests to run.</p>
  <BranchPair v-if="g.scope" head-label="Pull request branch" base-label="Base branch" />
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p class="lead-summary">{{ data.summary }}</p>
    <p class="meta">
      <span>Base <code>{{ data.base.ref }}</code></span>
      <span v-if="data.head">head <code>{{ data.head.ref }}</code></span>
      <span>{{ data.mode === 'graph' ? 'Compared graph to graph' : 'Matched from changed files' }}</span>
      <span>{{ data.changed }} changed nodes</span>
      <span>{{ data.dependents }} dependents</span>
      <span v-if="data.unmatched_files">{{ data.unmatched_files }} changed files not in the graph</span>
    </p>
    <p v-if="data.capped" class="flash err" role="status">The dependent list hit its limit; the impact may be larger.</p>
    <template v-if="data.files?.length">
      <h2>Changed files</h2>
      <ul><li v-for="f in data.files" :key="f"><code>{{ f }}</code></li></ul>
    </template>
    <h2>Most significant changes</h2>
    <NodeTable :nodes="data.changed_top" show-score><template #empty>No changed nodes.</template></NodeTable>
    <h2>Dependent files</h2>
    <table v-if="data.dependent_files?.length">
      <thead><tr><th scope="col">File</th><th scope="col">Dependent nodes</th></tr></thead>
      <tbody><tr v-for="f in data.dependent_files" :key="f.path"><td><code>{{ f.path }}</code></td><td>{{ f.nodes }}</td></tr></tbody>
    </table>
    <p v-else class="empty">Nothing else depends on the change.</p>
    <template v-if="data.test_files?.length">
      <h2>Test files</h2>
      <ul><li v-for="f in data.test_files" :key="f"><code>{{ f }}</code></li></ul>
    </template>
    <template v-if="data.communities?.length">
      <h2>Communities touched</h2>
      <table>
        <thead><tr><th scope="col">Community</th><th scope="col">Changed</th><th scope="col">Dependents</th></tr></thead>
        <tbody><tr v-for="c in data.communities" :key="c.id"><td>{{ c.label }} <span class="hint">#{{ c.id }}</span></td><td>{{ c.changed }}</td><td>{{ c.dependents }}</td></tr></tbody>
      </table>
    </template>
    <ImpactDetails :tests="data.tests" :test-runs="data.test_runs" :tests-capped="data.tests_capped" :changes-with="data.changes_with" :groups="data.groups" :monitors="data.monitors" />
  </template>
  <p v-else-if="g.scope && !head && !loading" class="empty">Choose the pull request branch.</p>
</template>
