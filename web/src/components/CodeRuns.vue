<script setup lang="ts">
// One line of code: the server's syntax runs ([class, text]) as spans
// classed tk-<class>, or the plain text when there are none. No HTML is
// inserted.
defineProps<{ text: string; runs?: string[][] | undefined }>();
</script>

<template>
  <template v-if="runs"><span v-for="(r, j) in runs" :key="j" :class="r[0] ? `tk-${r[0]}` : undefined">{{ r[1] }}</span></template>
  <template v-else>{{ text }}</template>
</template>
