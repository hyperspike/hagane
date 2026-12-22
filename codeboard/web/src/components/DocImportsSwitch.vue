<script setup lang="ts">
import { ref, watch } from 'vue'
import { api, call, ApiError, toApiError } from '@/api/client'
import type { DocImports } from '@/api/types'
import ErrorBanner from '@/components/ErrorBanner.vue'

// The scope's decision-import switch (docs/decisions/decision-record-memories.md),
// shown to maintainers.
const props = defineProps<{ scope: string }>()
const state = ref<DocImports | null>(null)
const busy = ref(false)
const error = ref<ApiError | null>(null)

async function load() {
  error.value = null
  try {
    state.value = await call(api.GET('/scope/doc-imports', { params: { query: { scope: props.scope } } }))
  } catch (e) {
    state.value = null
    error.value = e instanceof ApiError ? e : toApiError(e)
  }
}
watch(() => props.scope, load, { immediate: true })

async function toggle() {
  if (!state.value || busy.value) return
  busy.value = true
  error.value = null
  try {
    state.value = await call(api.POST('/scope/doc-imports', { body: { scope: props.scope, enabled: !state.value.doc_imports } }))
  } catch (e) {
    error.value = e instanceof ApiError ? e : toApiError(e)
  } finally {
    busy.value = false
  }
}
</script>

<template>
  <section v-if="state" class="doc-imports">
    <h2>Decision records</h2>
    <p>
      Decision imports are <strong data-testid="doc-imports-state">{{ state.doc_imports ? 'on' : 'off' }}</strong>.
      While they are on, clients syncing this scope's repositories turn the decision records on the default branch
      (<code>docs/decisions/*.md</code> and <code>docs/adr/**/*.md</code> unless <code>.codeboard/config</code> says otherwise)
      into decision memories. They arrive as proposals in the review queue; nothing is approved without a maintainer.
      Imports put document text on the server, so they need this scope's source mode to be <code>full</code>
      (it is <code>{{ state.mode }}</code>). Turning them off keeps memories already imported.
    </p>
    <p v-if="state.can_change">
      <button type="button" :disabled="busy || (!state.doc_imports && state.mode !== 'full')" @click="toggle">
        {{ state.doc_imports ? 'Turn decision imports off' : 'Turn decision imports on' }}
      </button>
    </p>
    <ErrorBanner :error="error" />
  </section>
  <ErrorBanner v-else :error="error" />
</template>
