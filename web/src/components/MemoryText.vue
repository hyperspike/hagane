<script setup lang="ts">
// Renders the server's pre-parsed memory text. Every tag maps to a fixed
// element; text is always a text node, never markup.
import type { MdNode } from '@/api/types'
import { safeHref } from '@/lib/format'

defineOptions({ name: 'MemoryText' })
defineProps<{ nodes: MdNode[] | null | undefined }>()

const containers = new Set(['p', 'h3', 'h4', 'h5', 'ul', 'ol', 'li', 'blockquote', 'em', 'strong'])
</script>

<template>
  <template v-for="(n, i) in nodes ?? []" :key="i">
    <template v-if="n.tag === 'text'">{{ n.text ?? '' }}</template>
    <component :is="n.tag" v-else-if="containers.has(n.tag)">{{ n.text ?? '' }}<MemoryText :nodes="n.children" /></component>
    <pre v-else-if="n.tag === 'pre'">{{ n.text ?? '' }}<MemoryText :nodes="n.children" /></pre>
    <code v-else-if="n.tag === 'code'">{{ n.text ?? '' }}<MemoryText :nodes="n.children" /></code>
    <hr v-else-if="n.tag === 'hr'">
    <br v-else-if="n.tag === 'br'">
    <template v-else-if="n.tag === 'a'">
      <a v-if="safeHref(n.href)" :href="safeHref(n.href)" rel="noopener noreferrer nofollow">{{ n.text ?? '' }}<MemoryText :nodes="n.children" /><template v-if="!n.text && !n.children?.length">{{ n.href }}</template></a>
      <span v-else class="link-text">{{ n.text ?? '' }}<MemoryText :nodes="n.children" /></span>
    </template>
    <span v-else-if="n.tag === 'image'" class="image-placeholder">[image: {{ n.text ?? '' }}]</span>
    <template v-else>{{ n.text ?? '' }}<MemoryText :nodes="n.children" /></template>
  </template>
</template>
