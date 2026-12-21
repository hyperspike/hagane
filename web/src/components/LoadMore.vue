<script setup lang="ts">
defineProps<{ loading: boolean }>();
defineEmits<{ more: [] }>();
</script>

<template>
  <div class="load-more">
    <button type="button" class="btn" :disabled="loading" @click="$emit('more')">{{ loading ? "Loading…" : "Show more" }}</button>
  </div>
</template>

<style scoped>
.load-more {
  display: flex;
  justify-content: center;
  padding: var(--space-3);
  border-top: var(--border-width) solid var(--color-border-default);
}
</style>
