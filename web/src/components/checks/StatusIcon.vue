<script setup lang="ts">
// A commit's combined status as one icon; pressing it lists the checks.
// Nothing shows for a commit no check has reported on.
import { onBeforeUnmount, ref, watch } from "vue";
import type { RepoRef } from "@/lib/links";
import Icon from "@/components/Icon.vue";
import { stateClass, stateIcon, stateWords, summary, useStatus } from "@/lib/statuses";
import ChecksList from "./ChecksList.vue";

const props = defineProps<{ repo: RepoRef; sha: string }>();
const st = useStatus(() => ({ repo: props.repo, sha: props.sha }));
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
  <span v-if="st.data?.statuses.length" ref="root" class="status">
    <button
      type="button"
      class="status-btn"
      :aria-expanded="open"
      :aria-label="`Checks: ${stateWords[st.data.state]} (${summary(st.data)})`"
      :title="summary(st.data)"
      @click="open = !open"
    >
      <Icon :name="stateIcon[st.data.state]" :class="stateClass[st.data.state]" />
    </button>
    <div v-if="open" class="pop" role="dialog" aria-label="Checks">
      <p class="pop-head small secondary">{{ summary(st.data) }}</p>
      <ChecksList :statuses="st.data.statuses" />
    </div>
  </span>
</template>

<style scoped>
.status {
  position: relative;
  display: inline-flex;
}

.status-btn {
  display: inline-flex;
  padding: 2px;
  border: 0;
  border-radius: var(--radius-default);
  background: none;
  cursor: pointer;
}

.status-btn:hover,
.status-btn[aria-expanded="true"] {
  background: var(--color-surface-inset);
}

.pop {
  position: absolute;
  top: calc(100% + 4px);
  left: 0;
  z-index: 20;
  width: min(440px, 90vw);
  padding: var(--space-2) var(--space-3);
  background: var(--color-surface-box-body);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
  font-weight: normal;
  text-align: left;
}

.pop-head {
  margin: 0 0 var(--space-1);
}
</style>
