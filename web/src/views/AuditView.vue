<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, q } from '@/api/client'
import { useAsync, qs } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ts } from '@/lib/format'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

const route = useRoute()
const router = useRouter()
const path = computed(() => String(route.params.path ?? ''))
const keys = ['actor', 'client', 'action', 'outcome', 'target', 'since', 'until'] as const
const filter = reactive<Record<(typeof keys)[number], string>>({ actor: '', client: '', action: '', outcome: '', target: '', since: '', until: '' })
watch(
  () => route.query,
  (v) => {
    for (const k of keys) filter[k] = qs(v[k])
  },
  { immediate: true },
)
const outcomes = ['success', 'denied', 'error']

const { data, error, loading } = useAsync(() => {
  const f: Record<string, string> = {}
  for (const k of keys) f[k] = qs(route.query[k])
  return call(api.GET('/scope/audit', { params: { query: q({ scope: path.value, ...f }) } }))
})
useTitle(() => `Audit log · ${path.value}`)

function apply() {
  router.push({ path: route.path, query: q({ ...filter }) })
}
</script>

<template>
  <h1>Audit log</h1>
  <p><RouterLink :to="`/s/${path}`">Back to scope</RouterLink> · <code>{{ data?.scope ?? path }}</code></p>
  <p>Maintainer audit log. Client-reported names describe software; they do not establish identity. Times are UTC.</p>
  <form class="filters" @submit.prevent="apply">
    <label>Actor ID <input v-model="filter.actor"></label>
    <label>Client name or OAuth ID <input v-model="filter.client"></label>
    <label>Action <input v-model="filter.action" placeholder="memory.create"></label>
    <label>Outcome <select v-model="filter.outcome"><option value="">Any</option><option v-for="o in outcomes" :key="o" :value="o">{{ o }}</option></select></label>
    <label>Memory / target ID <input v-model="filter.target"></label>
    <label>From <input v-model="filter.since" type="date"></label>
    <label>Through <input v-model="filter.until" type="date"></label>
    <button type="submit">Filter</button>
  </form>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p class="hint">Showing up to {{ data.limit }} newest matching events in this scope. Filters match exact values. Narrow the dates to find older events. Scope-less denials are restricted to operators.</p>
    <template v-if="data.rows.length">
      <article v-for="r in data.rows" :key="r.id" class="audit-row">
        <p>{{ ts(r.occurred_at) }} · <strong>{{ r.action }}</strong> · {{ r.outcome }} · {{ r.actor_name ?? '' }}</p>
        <p>Via {{ r.client }} · {{ r.target_type }} <code>{{ r.target_id }}</code></p>
        <details>
          <summary>Audit details and correlation IDs</summary>
          <p>Actor: {{ r.actor_id ?? '' }} · Request: {{ r.request_id ?? '' }}</p>
          <pre>{{ r.detail }}</pre>
        </details>
      </article>
    </template>
    <p v-else>No matching audit events.</p>
  </template>
</template>
