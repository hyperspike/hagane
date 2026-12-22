<script setup lang="ts">
// Picks the scope, repository and branch of the graph a page shows.
import { computed, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { loadGraphList, graphListRef, reposOf } from '@/lib/graphList'
import { useGraphRef } from '@/lib/graph'
import { toApiError, type ApiError } from '@/api/client'
import ErrorBanner from './ErrorBanner.vue'

const props = defineProps<{ withRef?: boolean }>()
const route = useRoute()
const router = useRouter()
const g = useGraphRef()
const list = graphListRef()
const error = ref<ApiError | null>(null)
loadGraphList().catch((e: unknown) => (error.value = toApiError(e)))

const scope = ref(g.value.scope)
const repo = ref(g.value.repo)
const branch = ref(g.value.ref)
watch(g, (v) => {
  scope.value = v.scope
  repo.value = v.repo
  branch.value = v.ref
})

const repos = computed(() => reposOf(list.value, scope.value))
const branches = computed(() => repos.value.get(repo.value) ?? (repos.value.size === 1 ? [...repos.value.values()][0] ?? [] : []))
const uid = Math.random().toString(36).slice(2, 8)

function onScope() {
  const r = [...reposOf(list.value, scope.value).keys()]
  repo.value = r.length === 1 ? (r[0] ?? '') : ''
  branch.value = ''
}

function go() {
  const query: Record<string, string> = { scope: scope.value }
  if (repo.value) query.repo = repo.value
  if (props.withRef !== false && branch.value) query.ref = branch.value
  router.push({ path: route.path, query })
}
</script>

<template>
  <ErrorBanner :error="error" />
  <form v-if="list" class="filters picker" @submit.prevent="go">
    <label :for="`gp-s-${uid}`">Scope
      <select :id="`gp-s-${uid}`" v-model="scope" @change="onScope">
        <option v-for="s in list.scopes" :key="s.scope.id" :value="s.scope.path">{{ s.scope.path }}</option>
      </select>
    </label>
    <label :for="`gp-r-${uid}`">Repository
      <select :id="`gp-r-${uid}`" v-model="repo" @change="branch = ''">
        <option v-if="repos.size !== 1" value="">Choose…</option>
        <option v-for="r in repos.keys()" :key="r" :value="r">{{ r }}</option>
      </select>
    </label>
    <label v-if="withRef !== false" :for="`gp-b-${uid}`">Branch
      <select :id="`gp-b-${uid}`" v-model="branch">
        <option value="">Default</option>
        <option v-for="b in branches" :key="b.id" :value="b.ref">{{ b.ref }}</option>
      </select>
    </label>
    <button type="submit">Show</button>
  </form>
</template>
