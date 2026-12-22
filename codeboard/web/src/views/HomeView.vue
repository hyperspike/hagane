<script setup lang="ts">
import { api, call } from '@/api/client'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

useTitle(() => 'Scopes')
const { data, error, loading } = useAsync(() => call(api.GET('/scopes')), () => 'home')
const depth = (n: number) => `depth-${Math.max(0, Math.min(8, n))}`
</script>

<template>
  <h1>Scopes</h1>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <template v-if="data.scopes.length">
      <p>Your scopes. Memories flow <strong>down</strong>: a scope shows its own memories and, read-only, those of the scopes above it. Nothing flows up unless a maintainer approves a promotion.</p>
      <nav aria-label="Scope tree">
        <ul class="tree">
          <li v-for="s in data.scopes" :key="s.id" :class="depth(s.indent)">
            <RouterLink :to="`/s/${s.path}`">{{ s.name }}</RouterLink> <span class="badge">{{ s.level }}</span> <code class="path">{{ s.path }}</code>
          </li>
        </ul>
      </nav>
    </template>
    <p v-else class="empty">You are not a member of any scope yet. A <em>scope</em> is a place where a team keeps shared knowledge (an organization, a team, a project). Ask a maintainer to add you; you will then see that scope's memories and everything inherited from the scopes above it.</p>
  </template>
</template>
