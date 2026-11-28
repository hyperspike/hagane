<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { session, csrfToken } from './api/session'
import { flash } from './lib/flash'
import { status } from './lib/status'
import { base } from './lib/base'
import { qs } from './lib/useAsync'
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

watch(
  () => route.fullPath,
  () => {
    q.value = route.name === 'search' ? qs(route.query.q) : ''
  },
  { immediate: true },
)

function search() {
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
</script>

<template>
  <a class="skip" href="#main">Skip to content</a>
  <header class="top">
    <RouterLink class="brand" to="/"><span class="brand-mark" aria-hidden="true">cb</span> Codeboard</RouterLink>
    <a class="setup-link" href="/welcome#setup">Agent setup</a>
    <template v-if="session.info">
      <nav aria-label="Main">
        <RouterLink to="/">Scopes</RouterLink>
        <RouterLink :to="{ path: '/search', query: scopePath ? { scope: scopePath } : {} }">Search</RouterLink>
        <RouterLink to="/graphs">Graphs</RouterLink>
        <RouterLink to="/account">Account</RouterLink>
      </nav>
      <span class="who">Signed in as <strong>{{ session.info.principal.display_name }}</strong></span>
      <form v-if="session.info.auth_method === 'session'" class="logout" method="post" :action="logoutAction">
        <input type="hidden" name="csrf" :value="csrfToken()">
        <button type="submit">Sign out</button>
      </form>
      <form class="search" role="search" @submit.prevent="search">
        <label class="sr" for="q">Search memories</label>
        <input id="q" ref="searchInput" v-model="q" name="q" type="search" placeholder="Search memories" maxlength="500" aria-keyshortcuts="/">
        <button type="submit">Search</button>
      </form>
    </template>
  </header>
  <main id="main" tabindex="-1">
    <p v-for="(m, i) in flash.messages" :key="i" class="flash" :class="m.kind" :role="m.kind === 'err' ? 'alert' : 'status'">{{ m.text }}</p>
    <ErrorBanner v-if="session.error && session.error.code !== 'unauthenticated'" :error="session.error" />
    <RouterView />
  </main>
  <footer>
    <span class="brand">Codeboard</span>
    <small v-if="status.requestId">Request ID: <code>{{ status.requestId }}</code></small>
    <small v-else-if="session.info?.server_version">Server {{ session.info.server_version }}</small>
  </footer>
</template>
