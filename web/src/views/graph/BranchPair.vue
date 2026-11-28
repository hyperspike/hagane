<script setup lang="ts">
// Picks a base and a head branch of the current repository.
import { computed, reactive, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { loadGraphList, graphListRef, branchesOf } from '@/lib/graphList'
import { useGraphRef } from '@/lib/graph'
import { qs } from '@/lib/useAsync'
import { toApiError, type ApiError } from '@/api/client'
import ErrorBanner from '@/components/ErrorBanner.vue'

const props = defineProps<{ headLabel: string; baseLabel: string; allowSince?: boolean }>()
const route = useRoute()
const router = useRouter()
const g = useGraphRef()
const list = graphListRef()
const error = ref<ApiError | null>(null)
loadGraphList().catch((e: unknown) => (error.value = toApiError(e)))
const branches = computed(() => branchesOf(list.value, g.value.scope, g.value.repo))
const form = reactive({ base: '', head: '', since: '' })
watch(
  () => route.query,
  (v) => {
    form.base = qs(v.base)
    form.head = qs(v.head) || qs(v.ref)
    form.since = qs(v.since)
  },
  { immediate: true },
)
function go() {
  const query: Record<string, string> = { scope: g.value.scope }
  if (g.value.repo) query.repo = g.value.repo
  if (form.head) query.head = form.head
  if (props.allowSince && form.since) query.since = form.since
  else if (form.base) query.base = form.base
  router.push({ path: route.path, query })
}
</script>

<template>
  <ErrorBanner :error="error" />
  <form class="filters" @submit.prevent="go">
    <label>{{ headLabel }}
      <select v-model="form.head" required>
        <option value="" disabled>Choose…</option>
        <option v-for="b in branches" :key="b.id" :value="b.ref">{{ b.ref }}</option>
      </select>
    </label>
    <label>{{ baseLabel }}
      <select v-model="form.base">
        <option value="">Default (main)</option>
        <option v-for="b in branches" :key="b.id" :value="b.ref">{{ b.ref }}</option>
      </select>
    </label>
    <label v-if="allowSince">or since commit <input v-model="form.since" placeholder="commit on the head branch" maxlength="64"></label>
    <button type="submit">Compare</button>
  </form>
  <p v-if="list && !branches.length" class="hint">No branch graphs found for this repository. Choose a repository with the picker above.</p>
</template>
