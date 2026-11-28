<script setup lang="ts">
import { reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, q } from '@/api/client'
import { useAsync, qs, qflag } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { fixed } from '@/lib/format'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import MemoryCard from '@/components/MemoryCard.vue'
import SourceLink from '@/components/SourceLink.vue'

useTitle(() => 'Search')
const route = useRoute()
const router = useRouter()
const form = reactive({ q: '', mode: 'hybrid', kind: '', overridden: false, superseded: false })
watch(
  () => route.query,
  (v) => {
    form.q = qs(v.q)
    form.mode = qs(v.mode) || 'hybrid'
    form.kind = qs(v.kind)
    form.overridden = qflag(v.overridden)
    form.superseded = qflag(v.superseded)
  },
  { immediate: true },
)

const { data, error, loading } = useAsync(() => {
  const m = qs(route.query.mode)
  const mode: 'hybrid' | 'fulltext' | 'vector' | undefined = m === 'fulltext' || m === 'vector' || m === 'hybrid' ? m : undefined
  return call(
    api.GET('/search', {
      params: {
        query: q({
          q: qs(route.query.q),
          scope: qs(route.query.scope),
          mode,
          kind: qs(route.query.kind),
          overridden: qflag(route.query.overridden) || undefined,
          superseded: qflag(route.query.superseded) || undefined,
        }),
      },
    }),
  )
})

function submit() {
  const scope = data.value?.scope || qs(route.query.scope)
  router.push({
    path: '/search',
    query: q({ scope, q: form.q, mode: form.mode, kind: form.kind, overridden: form.overridden ? '1' : '', superseded: form.superseded ? '1' : '' }),
  })
}
</script>

<template>
  <h1>Search</h1>
  <Loading :loading="loading" label="Searching…" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p v-if="!data.scope" class="empty">Join a scope to search its memories.</p>
    <template v-else>
      <form class="filters" role="search" @submit.prevent="submit">
        <label>Search <input v-model="form.q" type="search" maxlength="500"></label>
        <label>Mode <select v-model="form.mode"><option value="hybrid">Hybrid</option><option value="fulltext">Full-text</option><option value="vector">Meaning only</option></select></label>
        <label>Kind <select v-model="form.kind"><option value="">Any</option><option v-for="k in data.kinds" :key="k" :value="k">{{ k }}</option></select></label>
        <label class="check"><input v-model="form.overridden" type="checkbox"> Include overridden</label>
        <label class="check"><input v-model="form.superseded" type="checkbox"> Include superseded</label>
        <button type="submit">Search</button>
      </form>
      <p>Searching <code>{{ data.scope }}</code> and the scopes above it.</p>
      <template v-if="data.ran">
        <p v-if="data.meta?.vector_status" class="hint">
          Retrieval: {{ data.meta.mode }}<template v-if="data.meta.vector_status !== 'ok'"> ({{ data.meta.vector_status }})</template>.
          <template v-if="data.meta.vector_message"> {{ data.meta.vector_message }}</template>
          <template v-if="data.meta.pending_embeddings"> {{ data.meta.pending_embeddings }} memories are still waiting for embeddings.</template>
          <template v-if="data.meta.overrides_in_effect"> {{ data.meta.overrides_in_effect }} inherited memories are hidden by approved overrides.</template>
        </p>
        <template v-if="data.results.length">
          <MemoryCard v-for="r in data.results" :key="r.id" :memory="r" :scope="data.scope">
            <template #badges><span v-if="r.overridden_by?.length" class="badge warn">Overridden at a lower scope</span></template>
            <template #meta>
              <span v-if="r.created_by_name">by {{ r.created_by_name }}</span>
              <span v-if="r.approved_by_name">approved by {{ r.approved_by_name }}</span>
            </template>
            <template #score><span :title="data.meta?.score_note || 'Rank-based, comparable only within this list'">score {{ fixed(r.score) }}</span></template>
            <template #after-meta><p v-if="r.source?.text" class="meta">Source: <SourceLink :link="r.source" /></p></template>
            <p v-for="s in r.similar" :key="s.other.id" class="override-note">
              Similar inherited memory: <RouterLink :to="`/m/${s.other.id}`">{{ s.other.title }}</RouterLink> from <code>{{ s.other.origin_scope }}</code> (similarity {{ fixed(s.similarity) }}). Lower scopes win only through an approved override: open the memory to propose one.
            </p>
          </MemoryCard>
        </template>
        <p v-else class="empty">No memories matched.</p>
      </template>
    </template>
  </template>
</template>
