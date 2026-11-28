<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, ApiError, toApiError } from '@/api/client'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ago } from '@/lib/format'
import { afterAction } from '@/lib/flash'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import TrustBadge from '@/components/TrustBadge.vue'

const route = useRoute()
const router = useRouter()
const path = computed(() => String(route.params.path ?? ''))
const { data, error, loading, reload } = useAsync(() => call(api.GET('/scope/review', { params: { query: { scope: path.value } } })))
useTitle(() => `Review queue · ${data.value?.scope.name ?? path.value}`)

// Show only memories imported from decision records in a repository.
const importedOnly = ref(false)
const items = computed(() => (data.value?.items ?? []).filter((i) => !importedOnly.value || i.imported))
const importedCount = computed(() => (data.value?.items ?? []).filter((i) => i.imported).length)

const busy = ref(false)
const actionError = ref<ApiError | null>(null)
async function applySupersession(id: string) {
  if (busy.value) return
  busy.value = true
  actionError.value = null
  try {
    const r = await call(api.POST('/memories/{id}/apply-import-supersession', { params: { path: { id } } }))
    await afterAction(router, r, { scope: path.value, reload })
  } catch (e) {
    actionError.value = e instanceof ApiError ? e : toApiError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <h1>Review queue</h1>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p><RouterLink :to="`/s/${data.scope.path}`">← {{ data.scope.name }}</RouterLink></p>
    <h2>Proposals awaiting review</h2>
    <p>Unverified or cited memories, newest revision each. Approving binds to the exact revision you open.</p>
    <p v-if="importedCount">
      <label><input v-model="importedOnly" type="checkbox" data-testid="imported-only" /> Imported from decision records only ({{ importedCount }})</label>
    </p>
    <ul v-if="items.length" class="queue">
      <li v-for="i in items" :key="i.id">
        <RouterLink :to="{ path: `/m/${i.id}`, query: { scope: data.scope.path } }">{{ i.title }}</RouterLink>
        <span class="badge kind">{{ i.kind }}</span> <TrustBadge :trust="i.trust" /> <span>revision {{ i.revision }} by {{ i.author }}, {{ ago(i.updated_at) }}</span>
        <span v-if="i.origin_scope !== data.scope.path"> in <code>{{ i.origin_scope }}</code></span>
        <span v-if="i.imported" class="badge">imported</span>
        <span v-if="i.requested" class="badge">review requested</span>
        <span v-if="i.proposes_override" class="badge warn">proposes an override</span>
        <span v-if="i.conflicts" class="badge warn">{{ i.conflicts }} similar in other scopes</span>
      </li>
    </ul>
    <p v-else class="empty">Nothing is waiting for review.</p>
    <template v-if="data.pending_supersessions?.length">
      <h2>Supersessions the repository asks for</h2>
      <p>These decision records say a newer record replaces them. The client that imported them could not supersede the memories, which needs a maintainer. Applying one marks the old memory superseded by the memory imported from the newer record.</p>
      <ErrorBanner :error="actionError" />
      <ul class="queue">
        <li v-for="p in data.pending_supersessions" :key="p.memory_id">
          <RouterLink :to="`/m/${p.memory_id}`">{{ p.title }}</RouterLink> →
          <RouterLink :to="`/m/${p.superseded_by}`">{{ p.replacement_title }}</RouterLink>
          <span> (<code>{{ p.path }}</code> in <code>{{ p.repo }}</code>)</span>
          <button type="button" :disabled="busy" @click="applySupersession(p.memory_id)">Apply</button>
        </li>
      </ul>
    </template>
    <h2>Promotion requests to this scope</h2>
    <ul v-if="data.promotions.length" class="queue">
      <li v-for="p in data.promotions" :key="p.id">
        <RouterLink :to="`/promotions/${p.id}`">{{ p.snapshot.title }}</RouterLink> <span class="badge">{{ p.status }}</span> from <code>{{ p.snapshot.source_scope }}</code>, submitted by {{ p.snapshot.submitted_by_name }}
      </li>
    </ul>
    <p v-else class="empty">No promotion requests. When a child scope's maintainer promotes an approved memory here, it appears in this list for a maintainer of this scope to accept or reject.</p>
  </template>
</template>
