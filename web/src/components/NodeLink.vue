<script setup lang="ts">
// A link to a graph node's page, in the current graph.
import { computed } from 'vue'
import { useGraphRef, graphLinkQuery } from '@/lib/graph'

const props = defineProps<{ nodeKey: string; label?: string }>()
const g = useGraphRef()
const to = computed(() => ({ path: '/graph/node', query: graphLinkQuery(g.value, { node: props.nodeKey }) }))
</script>

<template>
  <RouterLink :to="to" class="node-link"><code>{{ label ?? nodeKey }}</code></RouterLink>
</template>
