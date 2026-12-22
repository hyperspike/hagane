<script setup lang="ts">
// The test, co-change, group and monitor sections shared by the node,
// affected and pull request impact views.
import type { TestCase, TestRun, ChangePartner, Group, Monitor } from '@/api/types'
import NodeLink from './NodeLink.vue'

defineProps<{
  tests?: TestCase[] | null
  testRuns?: TestRun[] | null
  testsCapped?: boolean
  changesWith?: ChangePartner[] | null
  groups?: Group[] | null
  monitors?: Monitor[] | null
  level?: 2 | 3
}>()
</script>

<template>
  <section v-if="testRuns?.length || tests?.length">
    <component :is="level === 3 ? 'h3' : 'h2'">Tests to run</component>
    <ul v-if="testRuns?.length" class="runs">
      <li v-for="(r, i) in testRuns" :key="i"><span class="badge">{{ r.framework }}</span> {{ r.tests }} test{{ r.tests === 1 ? '' : 's' }}: <code class="cmd">{{ r.command }}</code></li>
    </ul>
    <p v-if="testsCapped" class="hint">The test list hit its limit; more tests may be affected.</p>
    <table v-if="tests?.length">
      <thead><tr><th scope="col">Test</th><th scope="col">Kind</th><th scope="col">File</th><th scope="col">Framework</th><th scope="col">Depth</th></tr></thead>
      <tbody>
        <tr v-for="t in tests" :key="t.key"><td><NodeLink :node-key="t.key" :label="t.name" /></td><td>{{ t.kind }}</td><td><code>{{ t.file }}</code></td><td>{{ t.framework ?? '' }}</td><td>{{ t.depth ?? '' }}</td></tr>
      </tbody>
    </table>
  </section>
  <section v-if="changesWith?.length">
    <component :is="level === 3 ? 'h3' : 'h2'">Usually changes with</component>
    <p class="hint">Files that history says change together with these. Did you forget one?</p>
    <table>
      <thead><tr><th scope="col">File</th><th scope="col">Partner</th><th scope="col">Provenance</th><th scope="col">Confidence</th></tr></thead>
      <tbody><tr v-for="(c, i) in changesWith" :key="i"><td><code>{{ c.file }}</code></td><td><code>{{ c.partner }}</code></td><td>{{ c.provenance }}</td><td>{{ c.confidence }}</td></tr></tbody>
    </table>
  </section>
  <section v-if="groups?.length">
    <component :is="level === 3 ? 'h3' : 'h2'">Groups</component>
    <div v-for="gr in groups" :key="gr.key" class="card">
      <h3><NodeLink :node-key="gr.key" :label="gr.name" /> <span class="badge">{{ gr.kind }}</span></h3>
      <ul>
        <li v-for="m in gr.members" :key="m.key"><NodeLink :node-key="m.key" /> <span class="badge">{{ m.role }}</span> <span class="hint">{{ m.kind }} in <code>{{ m.file }}</code></span></li>
      </ul>
      <p v-if="gr.members_capped" class="hint">More members than shown.</p>
      <template v-if="gr.untouched?.length">
        <p>Members not touched by this change:</p>
        <ul><li v-for="u in gr.untouched" :key="u"><NodeLink :node-key="u" /></li></ul>
      </template>
    </div>
  </section>
  <section v-if="monitors?.length">
    <component :is="level === 3 ? 'h3' : 'h2'">Alerts and dashboards</component>
    <ul>
      <li v-for="m in monitors" :key="m.key"><NodeLink :node-key="m.key" :label="m.name" /> <span class="badge">{{ m.kind }}</span>
        <template v-if="m.metrics?.length"> metrics: <code v-for="x in m.metrics" :key="x" class="tag">{{ x }}</code></template>
      </li>
    </ul>
  </section>
</template>
