<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { api, call } from '@/api/client'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ago } from '@/lib/format'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import TrustBadge from '@/components/TrustBadge.vue'

const route = useRoute()
const path = computed(() => String(route.params.path ?? ''))
const { data, error, loading } = useAsync(() => call(api.GET('/scope/review', { params: { query: { scope: path.value } } })))
useTitle(() => `Review queue · ${data.value?.scope.name ?? path.value}`)
</script>

<template>
  <h1>Review queue</h1>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p><RouterLink :to="`/s/${data.scope.path}`">← {{ data.scope.name }}</RouterLink></p>
    <h2>Proposals awaiting review</h2>
    <p>Unverified or cited memories, newest revision each. Approving binds to the exact revision you open.</p>
    <ul v-if="data.items.length" class="queue">
      <li v-for="i in data.items" :key="i.id">
        <RouterLink :to="{ path: `/m/${i.id}`, query: { scope: data.scope.path } }">{{ i.title }}</RouterLink>
        <span class="badge kind">{{ i.kind }}</span> <TrustBadge :trust="i.trust" /> <span>revision {{ i.revision }} by {{ i.author }}, {{ ago(i.updated_at) }}</span>
        <span v-if="i.origin_scope !== data.scope.path"> in <code>{{ i.origin_scope }}</code></span>
        <span v-if="i.requested" class="badge">review requested</span>
        <span v-if="i.proposes_override" class="badge warn">proposes an override</span>
        <span v-if="i.conflicts" class="badge warn">{{ i.conflicts }} similar in other scopes</span>
      </li>
    </ul>
    <p v-else class="empty">Nothing is waiting for review.</p>
    <h2>Promotion requests to this scope</h2>
    <ul v-if="data.promotions.length" class="queue">
      <li v-for="p in data.promotions" :key="p.id">
        <RouterLink :to="`/promotions/${p.id}`">{{ p.snapshot.title }}</RouterLink> <span class="badge">{{ p.status }}</span> from <code>{{ p.snapshot.source_scope }}</code>, submitted by {{ p.snapshot.submitted_by_name }}
      </li>
    </ul>
    <p v-else class="empty">No promotion requests. When a child scope's maintainer promotes an approved memory here, it appears in this list for a maintainer of this scope to accept or reject.</p>
  </template>
</template>
