<script setup lang="ts">
// The graph section's sub-navigation and the graph being shown.
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import type { Graph } from '@/api/types'
import { useGraphRef, graphLinkQuery } from '@/lib/graph'
import { ago } from '@/lib/format'

defineProps<{ graph?: Graph | null | undefined }>()
const route = useRoute()
const g = useGraphRef()
const links = [
  { path: '/graph/report', label: 'Report' },
  { path: '/graph/explore', label: 'Explore' },
  { path: '/graph/decisions', label: 'Decisions' },
  { path: '/graph/advisories', label: 'Advisories' },
  { path: '/graph/search', label: 'Search code' },
  { path: '/graph/diff', label: 'Diff' },
  { path: '/graph/impact', label: 'Pull request impact' },
  { path: '/graph/export', label: 'Export' },
]
const q = computed(() => graphLinkQuery(g.value))
</script>

<template>
  <nav class="subnav" aria-label="Graph">
    <RouterLink v-for="l in links" :key="l.path" :to="{ path: l.path, query: q }" :aria-current="route.path === l.path ? 'page' : undefined">{{ l.label }}</RouterLink>
    <RouterLink to="/graphs">All graphs</RouterLink>
  </nav>
  <p v-if="graph" class="meta graph-id">
    <span>Repository <code>{{ graph.repo }}</code></span>
    <span>branch <code>{{ graph.ref }}</code></span>
    <span>in <code>{{ g.scope }}</code></span>
    <span v-if="graph.head_commit">at <code>{{ graph.head_commit.slice(0, 12) }}</code></span>
    <span>updated {{ ago(graph.updated_at) }}</span>
    <span v-if="graph.analytics_pending" class="badge warn">Analytics pending: hubs and communities may be out of date</span>
  </p>
</template>
