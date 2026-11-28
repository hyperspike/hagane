<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { api, call, q } from '@/api/client'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { useGraphRef, where } from '@/lib/graph'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import GraphNav from '@/components/GraphNav.vue'
import GraphPicker from '@/components/GraphPicker.vue'
import NodeLink from '@/components/NodeLink.vue'
import BranchPair from './BranchPair.vue'

useTitle(() => 'Graph diff')
const route = useRoute()
const g = useGraphRef()
const head = computed(() => qs(route.query.head))
const { data, error, loading } = useAsync(async () => {
  if (!g.value.scope || !head.value) return undefined
  return call(
    api.GET('/graph/diff', {
      params: { query: q({ scope: g.value.scope, repo: g.value.repo, head: head.value, base: qs(route.query.base), since: qs(route.query.since) }) },
    }),
  )
})
</script>

<template>
  <h1>Graph diff</h1>
  <GraphNav :graph="data?.head" />
  <GraphPicker :with-ref="false" />
  <p>What changed between two branch graphs, or on one branch since a commit.</p>
  <BranchPair v-if="g.scope" head-label="Head branch" base-label="Base branch" allow-since />
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p class="meta"><span>Base <code>{{ data.base.ref }}</code><template v-if="data.base.head_commit"> at <code>{{ data.base.head_commit.slice(0, 12) }}</code></template></span><span>head <code>{{ data.head.ref }}</code><template v-if="data.head.head_commit"> at <code>{{ data.head.head_commit.slice(0, 12) }}</code></template></span><span v-if="data.ingests">{{ data.ingests }} ingests</span></p>
    <p v-if="data.warning" class="notice">{{ data.warning }}</p>
    <p v-if="data.capped" class="flash err" role="status">The change lists hit their limit; the counts are complete.</p>
    <p v-if="data.incomplete" class="notice">The history between these graphs is incomplete, so the diff may miss changes.</p>
    <h2>Summary</h2>
    <table>
      <thead><tr><th scope="col"></th><th scope="col">Added</th><th scope="col">Removed</th><th scope="col">Changed / rewired</th></tr></thead>
      <tbody>
        <tr><th scope="row">Nodes</th><td>{{ data.nodes.added }}</td><td>{{ data.nodes.removed }}</td><td>{{ data.nodes.changed }}</td></tr>
        <tr><th scope="row">Edges</th><td>{{ data.edges.added }}</td><td>{{ data.edges.removed }}</td><td>+{{ data.edges.rewired_added }} / −{{ data.edges.rewired_removed }}</td></tr>
      </tbody>
    </table>
    <h2>Files</h2>
    <table v-if="data.files?.length">
      <thead><tr><th scope="col">File</th><th scope="col">Added</th><th scope="col">Removed</th><th scope="col">Changed</th></tr></thead>
      <tbody><tr v-for="f in data.files" :key="f.file"><td><code>{{ f.file }}</code></td><td>{{ f.added }}</td><td>{{ f.removed }}</td><td>{{ f.changed }}</td></tr></tbody>
    </table>
    <p v-else class="empty">No files changed.</p>
    <h2>Node changes</h2>
    <table v-if="data.node_changes?.length">
      <thead><tr><th scope="col">Change</th><th scope="col">Node</th><th scope="col">Kind</th><th scope="col">File</th><th scope="col">Details</th></tr></thead>
      <tbody>
        <tr v-for="(c, i) in data.node_changes" :key="i" :class="`chg-${c.change}`">
          <td><span class="badge">{{ c.change }}</span></td>
          <td><NodeLink v-if="c.change !== 'removed'" :node-key="c.key" /><code v-else>{{ c.key }}</code></td>
          <td>{{ c.kind }}</td><td><code>{{ c.file }}</code></td>
          <td>
            <template v-if="c.fields?.length">changed: {{ c.fields.join(', ') }}</template>
            <div v-if="c.old_signature" class="sig del"><span class="sr">Old signature: </span><code>− {{ c.old_signature }}</code></div>
            <div v-if="c.new_signature" class="sig add"><span class="sr">New signature: </span><code>+ {{ c.new_signature }}</code></div>
          </td>
        </tr>
      </tbody>
    </table>
    <p v-else class="empty">No node changes.</p>
    <h2>Edge changes</h2>
    <table v-if="data.edge_changes?.length">
      <thead><tr><th scope="col">Change</th><th scope="col">From</th><th scope="col">Edge</th><th scope="col">To</th><th scope="col">Where</th></tr></thead>
      <tbody>
        <tr v-for="(c, i) in data.edge_changes" :key="i">
          <td><span class="badge">{{ c.change }}</span><span v-if="c.rewired" class="badge">rewired</span></td>
          <td><code>{{ c.src }}</code></td><td>{{ c.edge_kind }} <span class="hint">{{ c.provenance }}</span></td><td><code>{{ c.dst }}</code></td><td><code>{{ where(c.file, c.line) }}</code></td>
        </tr>
      </tbody>
    </table>
    <p v-else class="empty">No edge changes.</p>
  </template>
  <p v-else-if="g.scope && !head && !loading" class="empty">Choose the branches to compare.</p>
</template>
