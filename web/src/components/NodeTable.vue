<script setup lang="ts">
import type { NodeView } from '@/api/types'
import { where } from '@/lib/graph'
import NodeLink from './NodeLink.vue'

defineProps<{ nodes: NodeView[] | null | undefined; caption?: string; showCommunity?: boolean; showScore?: boolean; showSimilarity?: boolean; showDepth?: boolean }>()
defineEmits<{ select: [node: NodeView] }>()
</script>

<template>
  <table v-if="nodes?.length">
    <caption v-if="caption">{{ caption }}</caption>
    <thead>
      <tr>
        <th scope="col">Node</th><th scope="col">Kind</th><th scope="col">Where</th><th scope="col">Degree</th>
        <th v-if="showScore" scope="col">Hub score</th>
        <th v-if="showCommunity" scope="col">Community</th>
        <th v-if="showSimilarity" scope="col">Similarity</th>
        <th v-if="showDepth" scope="col">Depth</th>
        <th v-if="$slots.actions" scope="col"><span class="sr">Actions</span></th>
      </tr>
    </thead>
    <tbody>
      <tr v-for="n in nodes" :key="n.key">
        <td><NodeLink :node-key="n.key" /><div v-if="n.signature" class="sig"><code>{{ n.signature }}</code></div></td>
        <td>{{ n.kind }}<template v-if="n.test"> · test</template></td>
        <td><code>{{ where(n.file, n.start_line) }}</code></td>
        <td>{{ n.degree }}</td>
        <td v-if="showScore">{{ n.hub_score?.toFixed(3) ?? '' }}</td>
        <td v-if="showCommunity">{{ n.community ?? '' }}</td>
        <td v-if="showSimilarity">{{ n.similarity?.toFixed(2) ?? '' }}</td>
        <td v-if="showDepth">{{ n.depth ?? '' }}</td>
        <td v-if="$slots.actions"><slot name="actions" :node="n" /></td>
      </tr>
    </tbody>
  </table>
  <p v-else class="empty"><slot name="empty">No nodes.</slot></p>
</template>
