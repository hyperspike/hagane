<script setup lang="ts">
// A signed commit's badge: Verified or Unverified; pressing it says who
// signed it and with which key, or why it doesn't verify. Unsigned commits
// show nothing.
import { onBeforeUnmount, ref, watch } from "vue";
import type { CommitVerification } from "@/api/types";
import { reasonWords, signedBy } from "@/lib/verify";

const props = defineProps<{ v: CommitVerification | undefined }>();
const open = ref(false);
const root = ref<HTMLElement>();
const away = (e: Event) => {
  if (root.value && !root.value.contains(e.target as Node)) open.value = false;
};
const esc = (e: KeyboardEvent) => {
  if (e.key === "Escape") open.value = false;
};
watch(open, (o) => {
  for (const [ev, f] of [["click", away], ["keydown", esc]] as const) (o ? document.addEventListener : document.removeEventListener).call(document, ev, f as EventListener);
});
onBeforeUnmount(() => (open.value = false));
</script>

<template>
  <span v-if="v && v.reason !== 'unsigned'" ref="root" class="verify">
    <button
      type="button"
      class="badge"
      :class="v.verified ? 'ok' : 'bad'"
      :aria-expanded="open"
      :title="v.verified ? signedBy(v) : reasonWords[v.reason]"
      @click="open = !open"
    >
      {{ v.verified ? "Verified" : "Unverified" }}
    </button>
    <div v-if="open" class="pop" role="dialog" :aria-label="v.verified ? 'Verified signature' : 'Unverified signature'">
      <p class="small">{{ v.verified ? signedBy(v) : reasonWords[v.reason] }}</p>
      <p v-if="v.key_fingerprint" class="small secondary">Key <span class="mono fp">{{ v.key_fingerprint }}</span></p>
    </div>
  </span>
</template>

<style scoped>
.verify {
  position: relative;
  display: inline-flex;
}

.badge {
  padding: 0 6px;
  border: var(--border-width) solid currentColor;
  border-radius: 999px;
  background: none;
  font-size: var(--font-size-small);
  line-height: 18px;
  cursor: pointer;
}

.ok {
  color: var(--color-success-text);
}

.bad {
  color: var(--color-attention-text);
}

.badge:hover,
.badge[aria-expanded="true"] {
  background: var(--color-surface-inset);
}

.pop {
  position: absolute;
  top: calc(100% + 4px);
  right: 0;
  z-index: 20;
  width: min(360px, 90vw);
  padding: var(--space-2) var(--space-3);
  background: var(--color-surface-box-body);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
  color: var(--color-text-default);
  font-weight: normal;
  text-align: left;
}

.pop p {
  margin: 0;
}

.pop p + p {
  margin-top: var(--space-1);
}

.fp {
  word-break: break-all;
}
</style>
