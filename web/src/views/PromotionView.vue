<script setup lang="ts">
import { computed, ref } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { api, call, ApiError, toApiError } from '@/api/client'
import type { ActionResult } from '@/api/types'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import { ts } from '@/lib/format'
import { afterAction } from '@/lib/flash'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'
import MemoryText from '@/components/MemoryText.vue'
import SourceLink from '@/components/SourceLink.vue'

const route = useRoute()
const router = useRouter()
const id = computed(() => String(route.params.id ?? ''))
const { data, error, loading, reload } = useAsync(() => call(api.GET('/promotions/{id}', { params: { path: { id: id.value } } })))
useTitle(() => (data.value ? `Promotion: ${data.value.request.snapshot.title}` : 'Promotion request'))

const note = ref('')
const busy = ref(false)
const actionError = ref<ApiError | null>(null)
async function act(fn: () => Promise<ActionResult>) {
  if (busy.value) return
  busy.value = true
  actionError.value = null
  try {
    await afterAction(router, await fn(), { reload })
    note.value = ''
  } catch (e) {
    actionError.value = e instanceof ApiError ? e : toApiError(e)
  } finally {
    busy.value = false
  }
}
const p = () => ({ path: { id: id.value } })
const accept = () => act(() => call(api.POST('/promotions/{id}/accept', { params: p(), body: note.value ? { note: note.value } : {} })))
const rejectReq = () => act(() => call(api.POST('/promotions/{id}/reject', { params: p() })))
const cancel = () => act(() => call(api.POST('/promotions/{id}/cancel', { params: p() })))
</script>

<template>
  <h1>Promotion request</h1>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p>
      Status: <span class="badge">{{ data.request.status }}</span> · Destination: <code v-if="data.destination">{{ data.destination.path }}</code><template v-else>the parent scope</template>
      · Source revision {{ data.request.snapshot.revision }}
    </p>
    <p class="notice">If accepted, this memory becomes part of the destination and is <strong>inherited by every scope below it</strong>. Lower scopes can still override it. Reviewers here see only the submitted snapshot, not the source scope's history or other memories.</p>
    <p v-if="data.findings.length" class="flash err" role="alert">Secret scan found possible credentials in: <template v-for="f in data.findings" :key="f.field + f.rule">{{ f.field }} ({{ f.rule }}) </template>. Accepting is blocked until the source is fixed.</p>
    <p v-else class="hint">Secret scan: nothing credential-shaped found in the snapshot.</p>
    <article class="card">
      <h2>{{ data.request.snapshot.title }}</h2>
      <p class="meta"><span class="badge kind">{{ data.request.snapshot.kind }}</span> from <code>{{ data.request.snapshot.source_scope }}</code> · submitted by {{ data.request.snapshot.submitted_by_name }}, {{ ts(data.request.snapshot.submitted_at) }}</p>
      <div class="content">
        <MemoryText v-if="data.request.snapshot.content_tree" :nodes="data.request.snapshot.content_tree" />
        <div v-else class="plain">{{ data.request.snapshot.content }}</div>
      </div>
      <template v-if="data.request.snapshot.rationale_tree || data.request.snapshot.rationale">
        <h3>Rationale</h3>
        <div v-if="data.request.snapshot.rationale_tree" class="content"><MemoryText :nodes="data.request.snapshot.rationale_tree" /></div>
        <div v-else class="content plain">{{ data.request.snapshot.rationale }}</div>
      </template>
      <p v-if="data.request.snapshot.source?.text" class="meta">Source: <SourceLink :link="data.request.snapshot.source" /></p>
      <template v-if="data.request.rationale_tree || data.request.rationale">
        <h3>Why promote</h3>
        <div v-if="data.request.rationale_tree" class="content"><MemoryText :nodes="data.request.rationale_tree" /></div>
        <div v-else class="content plain">{{ data.request.rationale }}</div>
      </template>
    </article>
    <h2>Audience</h2>
    <p>
      <template v-if="data.destination">Readers of <code>{{ data.destination.path }}</code> and of every scope below it will see this memory.</template>
      <template v-if="data.members >= 0"> The destination has {{ data.members }} direct member{{ data.members === 1 ? '' : 's' }}.</template>
    </p>
    <ErrorBanner :error="actionError" />
    <template v-if="data.request.status === 'pending'">
      <template v-if="data.dest_maintainer">
        <form class="stack" @submit.prevent="accept">
          <label for="note">Note (optional)</label><input id="note" v-model="note" maxlength="2000">
          <button class="primary" type="submit" :disabled="data.findings.length > 0 || busy">Accept into {{ data.destination?.name ?? 'destination' }}</button>
        </form>
        <form @submit.prevent="rejectReq"><button type="submit" :disabled="busy">Reject request</button></form>
      </template>
      <form v-if="data.source_visible" @submit.prevent="cancel"><button type="submit" :disabled="busy">Cancel request</button></form>
    </template>
    <p v-if="data.request.result_memory_id"><RouterLink :to="`/m/${data.request.result_memory_id}`">Open the promoted memory</RouterLink></p>
    <p v-if="data.request.source_memory_id && data.source_visible"><RouterLink :to="`/m/${data.request.source_memory_id}`">Open the source memory</RouterLink></p>
  </template>
</template>
