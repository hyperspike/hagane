<script setup lang="ts">
import type { ApiError } from '@/api/client'

defineProps<{ error: ApiError | null | undefined }>()
</script>

<template>
  <div v-if="error" class="flash err" role="alert">
    <p>{{ error.message }}</p>
    <p v-if="error.requestId" class="small">Request ID: <code>{{ error.requestId }}</code></p>
    <template v-if="error.candidates?.length">
      <p>It matched several nodes:</p>
      <ul>
        <li v-for="c in error.candidates" :key="c.key"><slot name="candidate" :node="c"><code>{{ c.key }}</code></slot></li>
      </ul>
    </template>
  </div>
</template>
