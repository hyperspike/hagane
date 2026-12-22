<script setup lang="ts">
import { trustLabel, trustText } from '@/lib/format'

defineProps<{ trust: string }>()
</script>

<template>
  <span class="badge" :class="`trust-${trust}`" :title="trustLabel(trust)">{{ trustText(trust) }}</span>
</template>
