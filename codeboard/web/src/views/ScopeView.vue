<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, q } from '@/api/client'
import type { MemoryCardT } from '@/api/types'
import { useAsync, qs, qflag } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { plural } from '@/lib/format'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import MemoryCard from '@/components/MemoryCard.vue'
import DocImportsSwitch from '@/components/DocImportsSwitch.vue'

const route = useRoute()
const router = useRouter()
const path = computed(() => String(route.params.path ?? ''))
const tab = computed(() => (qs(route.query.tab) === 'inherited' ? 'inherited' : 'own'))
const showOver = computed(() => qflag(route.query.overridden))
const filter = reactive({ kind: '', trust: '', status: '', since: '', until: '' })
watch(
  () => route.query,
  (v) => {
    filter.kind = qs(v.kind)
    filter.trust = qs(v.trust)
    filter.status = qs(v.status)
    filter.since = qs(v.since)
    filter.until = qs(v.until)
  },
  { immediate: true },
)

const { data, error, loading } = useAsync(() =>
  call(
    api.GET('/scope/memories', {
      params: {
        query: q({
          scope: path.value,
          kind: qs(route.query.kind),
          trust: qs(route.query.trust),
          status: qs(route.query.status),
          since: qs(route.query.since),
          until: qs(route.query.until),
          overridden: showOver.value || undefined,
        }),
      },
    }),
  ),
)
useTitle(() => data.value?.scope.name ?? path.value)

// Own memory ID → the inherited memories it overrides; inherited ID → its overrider.
const overridesBy = computed(() => {
  const m = new Map<string, MemoryCardT[]>()
  for (const o of data.value?.overrides ?? []) m.set(o.by.id, [...(m.get(o.by.id) ?? []), o.overridden])
  return m
})
const overriddenBy = computed(() => {
  const m = new Map<string, MemoryCardT>()
  for (const o of data.value?.overrides ?? []) m.set(o.overridden.id, o.by)
  return m
})

function filterQuery(t: string, extra: Record<string, string> = {}) {
  return { path: route.path, query: q({ tab: t, ...filter, ...extra }) }
}
function applyFilters() {
  router.push(filterQuery(tab.value, showOver.value ? { overridden: '1' } : {}))
}
const truncated = (count: string | undefined) => !!count && count.endsWith('+')
</script>

<template>
  <h1>{{ data?.scope.name ?? path }}</h1>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p class="crumbs" aria-label="Scope path">
      <template v-for="a in data.ancestors" :key="a.id"><RouterLink :to="`/s/${a.path}`">{{ a.name }}</RouterLink> › </template>
      <strong>{{ data.scope.name }}</strong> <span class="badge">{{ data.scope.level }}</span> <span class="badge">your role: {{ data.role }}</span>
    </p>
    <p class="actions">
      <RouterLink :to="{ path: '/search', query: { scope: data.scope.path } }">Search here</RouterLink>
      <template v-if="data.can_review">
        · <RouterLink :to="`/review/${data.scope.path}`">Review queue</RouterLink>
        · <RouterLink :to="`/members/${data.scope.path}`">Members</RouterLink>
        · <RouterLink :to="`/audit/${data.scope.path}`">Audit log</RouterLink>
      </template>
      · <RouterLink :to="{ path: '/graphs', query: { scope: data.scope.path } }">Code graphs</RouterLink>
    </p>
    <DocImportsSwitch v-if="data.can_review" :scope="data.scope.path" />
    <form class="filters" @submit.prevent="applyFilters">
      <label>Kind <select v-model="filter.kind"><option value="">Any</option><option v-for="k in data.kinds" :key="k" :value="k">{{ k }}</option></select></label>
      <label>Trust <select v-model="filter.trust"><option value="">Any</option><option value="unverified">Unverified</option><option value="cited">Cited</option><option value="approved">Approved</option></select></label>
      <label>Status <select v-model="filter.status"><option value="">Active</option><option value="superseded">Superseded</option><option value="archived">Archived</option></select></label>
      <label>Updated from <input v-model="filter.since" type="date"></label>
      <label>to <input v-model="filter.until" type="date"></label>
      <button type="submit">Filter</button>
    </form>
    <nav class="tabs" aria-label="Memories">
      <RouterLink :to="filterQuery('own')" :aria-current="tab === 'own' ? 'page' : undefined">This scope's memories ({{ data.own_count }})</RouterLink>
      <RouterLink :to="filterQuery('inherited')" :aria-current="tab === 'inherited' ? 'page' : undefined">Inherited from ancestors ({{ data.inherited_count }})</RouterLink>
    </nav>
    <template v-if="tab === 'own'">
      <p v-if="truncated(data.own_count)" class="hint">Showing the most recent {{ data.limit }} matches. Narrow the filters to see others.</p>
      <template v-if="data.own.length">
        <template v-for="m in data.own" :key="m.id">
          <MemoryCard :memory="m" :scope="data.scope.path" />
          <div v-if="overridesBy.get(m.id)?.length" class="override-note">
            <p>Overrides {{ overridesBy.get(m.id)?.length }} inherited {{ plural(overridesBy.get(m.id)?.length ?? 0, 'memory', 'memories') }} here: lowest scope wins.</p>
            <details :open="showOver">
              <summary>Show overridden</summary>
              <ul><li v-for="o in overridesBy.get(m.id)" :key="o.id"><RouterLink :to="`/m/${o.id}`">{{ o.title }}</RouterLink> <span class="badge inh">from {{ o.origin_scope }}</span></li></ul>
            </details>
          </div>
        </template>
      </template>
      <p v-else class="empty">This scope has no memories matching these filters. A scope's own memories are written here by its members and agents; they start unverified until a maintainer approves them. Memories from the scopes above are on the <RouterLink :to="filterQuery('inherited')">Inherited</RouterLink> tab.</p>
    </template>
    <template v-else>
      <p v-if="truncated(data.inherited_count)" class="hint">Showing the most recent {{ data.limit }} inherited matches. Narrow the filters to see others.</p>
      <p class="hint">
        Inherited memories come from the scopes above this one. They are read-only here and apply to this scope unless a lower scope overrides them.
        <template v-if="data.hidden">
          {{ data.hidden }} hidden because an approved memory in a lower scope overrides {{ data.hidden === 1 ? 'it' : 'them' }}: lowest scope wins.
          <RouterLink :to="filterQuery('inherited', { overridden: '1' })">Show overridden</RouterLink>
        </template>
        <RouterLink v-if="showOver" :to="filterQuery('inherited')">Hide overridden</RouterLink>
      </p>
      <template v-if="data.inherited.length">
        <section v-for="g in data.inherited" :key="g.scope.id">
          <h2>From <code>{{ g.scope.path }}</code> <span class="badge">{{ g.scope.level }}</span></h2>
          <template v-for="m in g.memories" :key="m.id">
            <MemoryCard :memory="m" :scope="data.scope.path" />
            <p v-if="overriddenBy.get(m.id)" class="override-note">
              Overridden at <code>{{ overriddenBy.get(m.id)?.origin_scope }}</code>: lowest scope wins. See <RouterLink :to="`/m/${overriddenBy.get(m.id)?.id}`">{{ overriddenBy.get(m.id)?.title }}</RouterLink>.
            </p>
          </template>
        </section>
      </template>
      <p v-else class="empty">Nothing is inherited here. Either this is a top-level scope, or the scopes above have no memories matching these filters.</p>
    </template>
  </template>
</template>
