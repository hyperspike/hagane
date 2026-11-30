<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { session, csrfToken, switchOrganization } from './api/session'
import { flash } from './lib/flash'
import { status } from './lib/status'
import { base } from './lib/base'
import { qs } from './lib/useAsync'
import { activity } from './lib/activity'
import { theme, toggleTheme } from './lib/theme'
import ErrorBanner from './components/ErrorBanner.vue'

const route = useRoute()
const router = useRouter()
const q = ref('')
const searchInput = ref<HTMLInputElement | null>(null)

// The search box searches the scope being viewed, as the portal did.
const scopePath = computed(() => {
  if (route.name === 'scope' || route.name === 'review' || route.name === 'members' || route.name === 'audit') return String(route.params.path ?? '')
  if (route.name === 'search' || route.name === 'memory') return qs(route.query.scope)
  return ''
})

// On graph pages the box searches code in the graph's scope (and
// repository), elsewhere memories.
const onGraph = computed(() => route.path.startsWith('/graph'))
const target = ref<'memories' | 'code'>('memories')

watch(
  () => route.fullPath,
  () => {
    q.value = route.name === 'search' || route.name === 'graph-search' ? qs(route.query.q) : ''
    target.value = onGraph.value ? 'code' : 'memories'
  },
  { immediate: true },
)

function search() {
  if (target.value === 'code') {
    const query: Record<string, string> = { q: q.value }
    const scope = onGraph.value ? qs(route.query.scope) : scopePath.value
    if (scope) query.scope = scope
    if (onGraph.value && qs(route.query.repo)) query.repo = qs(route.query.repo)
    if (route.name === 'graph-search' && qs(route.query.mode)) query.mode = qs(route.query.mode)
    router.push({ path: '/graph/search', query })
    return
  }
  const query: Record<string, string> = { q: q.value }
  if (scopePath.value) query.scope = scopePath.value
  router.push({ path: '/search', query })
}

// "/" focuses the search box, unless typing somewhere already.
function onKey(e: KeyboardEvent) {
  if (e.key !== '/' || e.ctrlKey || e.metaKey || e.altKey) return
  const t = e.target as HTMLElement | null
  if (t && (t.isContentEditable || /^(INPUT|TEXTAREA|SELECT)$/.test(t.tagName))) return
  e.preventDefault()
  searchInput.value?.focus()
}
onMounted(() => document.addEventListener('keydown', onKey))
onBeforeUnmount(() => document.removeEventListener('keydown', onKey))

const logoutAction = `${base}/logout`

// A session acts in one organization at a time; people in several switch
// here (docs/decisions/portal-admin.md).
const activeOrgs = computed(() => (session.info?.organizations ?? []).filter((o) => o.status === 'active'))
const currentOrg = computed(() => session.info?.organization?.path ?? '')
function onOrgChange(e: Event) {
  const v = (e.target as HTMLSelectElement).value
  if (v && v !== currentOrg.value) void switchOrganization(v)
}

const activityLabel = computed(() => {
  const live = activity.state === 'live' ? ', live' : ''
  const n = route.name !== 'activity' ? activity.unseen : 0
  return `Activity${live}${n ? `, ${n} new` : ''}`
})
</script>

<template>
  <a class="skip" href="#main">Skip to content</a>
  <header class="top">
    <RouterLink class="brand" to="/"><span class="brand-mark" aria-hidden="true">cb</span> Codeboard</RouterLink>
    <a class="setup-link" href="/welcome#setup">Agent setup</a>
    <button type="button" class="theme-toggle" :aria-label="theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'" :title="theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme'" @click="toggleTheme">
      <span aria-hidden="true">{{ theme === 'dark' ? '☀' : '☾' }}</span>
    </button>
    <template v-if="session.info">
      <nav aria-label="Main">
        <RouterLink to="/">Scopes</RouterLink>
        <RouterLink :to="{ path: '/search', query: scopePath ? { scope: scopePath } : {} }">Search</RouterLink>
        <RouterLink to="/graphs">Graphs</RouterLink>
        <RouterLink to="/activity" :aria-label="activityLabel"><span class="live-dot" :class="{ on: activity.state === 'live' }" aria-hidden="true"></span>Activity<span v-if="activity.unseen && route.name !== 'activity'" class="nav-count" aria-hidden="true">{{ activity.unseen }}</span></RouterLink>
        <RouterLink to="/account">Account</RouterLink>
      </nav>
      <span class="who">Signed in as <strong>{{ session.info.principal.display_name }}</strong></span>
      <span v-if="activeOrgs.length > 1" class="org-switch">
        <label for="org-in">Organization</label>
        <select id="org-in" :value="currentOrg" @change="onOrgChange">
          <option v-if="!currentOrg" value="" disabled>Choose…</option>
          <option v-for="o in activeOrgs" :key="o.id" :value="o.path">{{ o.name }}</option>
        </select>
      </span>
      <span v-else-if="session.info.organization" class="org-name">{{ session.info.organization.name }}</span>
      <form v-if="session.info.auth_method === 'session'" class="logout" method="post" :action="logoutAction">
        <input type="hidden" name="csrf" :value="csrfToken()">
        <button type="submit">Sign out</button>
      </form>
      <form class="search" role="search" @submit.prevent="search">
        <label class="sr" for="q-in">Search in</label>
        <select id="q-in" v-model="target" class="search-in">
          <option value="memories">Memories</option>
          <option value="code">Code</option>
        </select>
        <label class="sr" for="q">{{ target === 'code' ? 'Search code' : 'Search memories' }}</label>
        <input id="q" ref="searchInput" v-model="q" name="q" type="search" :placeholder="target === 'code' ? 'Search code' : 'Search memories'" maxlength="500" aria-keyshortcuts="/">
        <button type="submit">Search</button>
      </form>
    </template>
  </header>
  <main id="main" tabindex="-1">
    <p v-for="(m, i) in flash.messages" :key="i" class="flash" :class="m.kind" :role="m.kind === 'err' ? 'alert' : 'status'">{{ m.text }}</p>
    <ErrorBanner v-if="session.error && session.error.code !== 'unauthenticated'" :error="session.error" />
    <p v-if="session.info && session.info.auth_method === 'session' && !session.info.organization" class="flash err" role="alert">
      {{ activeOrgs.length ? 'Choose an organization above to see its scopes.' : 'You are not an active member of any organization. Ask an owner to add you.' }}
    </p>
    <RouterView />
  </main>
  <footer>
    <span class="brand">Codeboard</span>
    <small v-if="status.requestId">Request ID: <code>{{ status.requestId }}</code></small>
    <small v-else-if="session.info?.server_version">Server {{ session.info.server_version }}</small>
  </footer>
</template>
