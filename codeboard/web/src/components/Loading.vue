<script setup lang="ts">
defineProps<{ loading: boolean; label?: string }>()
</script>

<template>
  <p v-if="loading" class="loading" role="status" aria-live="polite">{{ label ?? 'Loading…' }}</p>
</template>
