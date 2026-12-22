<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import { api, call } from '@/api/client'
import { useAsync } from '@/lib/useAsync'
import { useTitle } from '@/lib/title'
import ErrorBanner from '@/components/ErrorBanner.vue'
import Loading from '@/components/Loading.vue'

const route = useRoute()
const path = computed(() => String(route.params.path ?? ''))
const { data, error, loading } = useAsync(() => call(api.GET('/scope/members', { params: { query: { scope: path.value } } })))
useTitle(() => `Members · ${data.value?.scope.name ?? path.value}`)
</script>

<template>
  <h1>Members</h1>
  <Loading :loading="loading" />
  <ErrorBanner :error="error" />
  <template v-if="data">
    <p><RouterLink :to="`/s/${data.scope.path}`">← {{ data.scope.name }}</RouterLink></p>
    <p>Direct members of this scope. Roles are managed with the operator CLI or API, not in the portal.</p>
    <table v-if="data.members.length">
      <thead><tr><th scope="col">Person</th><th scope="col">Role</th><th scope="col">Cascades to child scopes</th><th scope="col">Source</th></tr></thead>
      <tbody>
        <tr v-for="m in data.members" :key="m.principal_id"><td>{{ m.display_name }}</td><td>{{ m.role }}</td><td>{{ m.cascade ? 'yes' : 'no' }}</td><td>{{ m.source }}</td></tr>
      </tbody>
    </table>
    <p v-else class="empty">No direct members. Access here comes from cascading grants on ancestor scopes.</p>
  </template>
</template>
