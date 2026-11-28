<script setup lang="ts">
// A memory's source URI: a link only when the server allowed the scheme.
import type { Link } from '@/api/types'
import { safeHref } from '@/lib/format'

defineProps<{ link: Link | undefined }>()
</script>

<template>
  <template v-if="link?.text">
    <a v-if="safeHref(link.href)" :href="safeHref(link.href)" rel="noopener noreferrer nofollow">{{ link.text }}</a>
    <code v-else>{{ link.text }}</code>
  </template>
</template>
