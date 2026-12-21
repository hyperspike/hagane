<script setup lang="ts">
import { absoluteTime, relativeTime } from "@/lib/format";

defineProps<{ at: string }>();
</script>

<template>
  <time :datetime="at" :title="absoluteTime(at)">{{ relativeTime(at) }}</time>
</template>
