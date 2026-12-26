<script setup lang="ts">
// Marks a confidential issue wherever it is listed or shown, so that nobody
// quotes one in public by mistake. On a comment, it marks a confidential
// comment (GitLab's internal note).
import Icon from "@/components/Icon.vue";

defineProps<{ comment?: boolean }>();
</script>

<template>
  <span
    class="tag confidential"
    :title="
      comment
        ? 'Only people who can read confidential issues here, and whoever wrote it, see this comment'
        : 'Only people who can read confidential issues here, its author and its assignees see this issue'
    "
  >
    <Icon name="eye-closed" :size="12" />Confidential
  </span>
</template>

<style scoped>
.confidential {
  flex-shrink: 0;
  background: transparent;
  border: var(--border-width) solid currentcolor;
  color: var(--color-attention-text);
}
</style>
