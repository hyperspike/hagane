<script setup lang="ts">
import type { DiffLine } from '@/api/types'

defineProps<{ lines: DiffLine[] }>()
</script>

<template>
  <pre class="diff" aria-label="Content changes"><span v-for="(l, i) in lines" :key="i" class="d" :class="{ add: l.op === '+', del: l.op === '-' }"><span class="sr">{{ l.op === '+' ? 'Added: ' : l.op === '-' ? 'Removed: ' : '' }}</span>{{ l.op }} {{ l.text }}
</span></pre>
</template>
