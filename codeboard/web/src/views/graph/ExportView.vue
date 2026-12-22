<script setup lang="ts">
import { ref } from 'vue'
import { useTitle } from '@/lib/title'
import { useGraphRef, graphQuery } from '@/lib/graph'
import { apiURL } from '@/lib/base'
import GraphNav from '@/components/GraphNav.vue'
import GraphPicker from '@/components/GraphPicker.vue'

useTitle(() => 'Export graph')
const g = useGraphRef()
const synthetic = ref(false)
const formats = [
  { id: 'graphml', name: 'GraphML', text: 'XML for Gephi, yEd, Cytoscape and NetworkX.' },
  { id: 'cypher', name: 'Cypher', text: 'CREATE statements to load the graph into Neo4j or Memgraph.' },
  { id: 'json', name: 'Node-link JSON', text: 'The node-link format of NetworkX and d3, for scripts and notebooks.' },
  { id: 'obsidian', name: 'Obsidian vault', text: 'A zip of Markdown notes, one per file, listing its symbols and linked along dependencies.' },
  { id: 'svg', name: 'SVG drawing', text: 'The whole graph at its stored layout, coloured by community, with the largest communities and top hubs labelled.' },
  { id: 'canvas', name: 'JSON Canvas', text: 'A map of files grouped by community, for Obsidian and other JSON Canvas apps. The largest communities only.' },
  { id: 'wiki', name: 'Markdown wiki', text: 'A zip of articles for people and agents: an index, one per community and one per top hub, all linked.' },
] as const
const url = (format: string) => apiURL('/graph/export', { ...graphQuery(g.value), format, synthetic: synthetic.value })
</script>

<template>
  <h1>Export graph</h1>
  <GraphNav />
  <GraphPicker />
  <p v-if="!g.scope" class="empty">Choose a scope and repository above, or pick one from <RouterLink to="/graphs">all graphs</RouterLink>.</p>
  <template v-else>
    <p>Download the whole graph. Large graphs are cut at the server's export limit.</p>
    <p><label class="check"><input v-model="synthetic" type="checkbox"> Include synthetic edges (similarity, co-change and groups)</label></p>
    <ul class="formats">
      <li v-for="f in formats" :key="f.id" class="card">
        <h2>{{ f.name }}</h2>
        <p>{{ f.text }}</p>
        <a class="button" :href="url(f.id)" download>Download {{ f.name }}</a>
      </li>
    </ul>
  </template>
</template>
