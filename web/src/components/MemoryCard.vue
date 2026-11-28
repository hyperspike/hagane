<script setup lang="ts">
import type { MemoryCardT } from '@/api/types'
import { ago } from '@/lib/format'
import MemoryText from './MemoryText.vue'
import TrustBadge from './TrustBadge.vue'

const props = defineProps<{ memory: MemoryCardT; scope?: string }>()
const to = () => ({ path: `/m/${props.memory.id}`, query: props.scope ? { scope: props.scope } : {} })
</script>

<template>
  <article class="card" :class="{ inherited: memory.inherited }">
    <h3><RouterLink :to="to()">{{ memory.title }}</RouterLink></h3>
    <p class="meta">
      <span class="badge kind">{{ memory.kind }}</span>
      <TrustBadge :trust="memory.trust" />
      <span v-if="memory.inherited" class="badge inh">Inherited · read-only</span>
      <span v-if="memory.status === 'superseded'" class="badge warn">Superseded</span>
      <span v-if="memory.status === 'archived'" class="badge warn">Archived</span>
      <slot name="badges" />
      <span>from <code>{{ memory.origin_scope }}</code></span>
      <slot name="meta" />
      <span>updated {{ ago(memory.updated_at) }}</span>
      <slot name="score" />
    </p>
    <slot name="after-meta" />
    <p v-if="memory.trust === 'unverified' || memory.trust === 'cited'" class="notice">Agent or contributor proposal. Not reviewed by a maintainer: do not treat as team policy.</p>
    <div class="content"><MemoryText :nodes="memory.excerpt" /></div>
    <slot />
  </article>
</template>
