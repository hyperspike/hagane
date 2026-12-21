<script setup lang="ts">
// Reactions under an issue or comment: each given one with its count,
// pressed when the caller gave it, and a picker to add another. Read-only
// when the caller may not react.
import { computed, ref } from "vue";
import type { ReactionContent } from "@/api/types";

const props = defineProps<{ counts: Record<string, number>; viewer: ReactionContent[]; canReact: boolean }>();
const emit = defineEmits<{ toggle: [content: ReactionContent, on: boolean] }>();

const ALL: { content: ReactionContent; emoji: string; name: string }[] = [
  { content: "+1", emoji: "👍", name: "thumbs up" },
  { content: "-1", emoji: "👎", name: "thumbs down" },
  { content: "laugh", emoji: "😄", name: "laugh" },
  { content: "hooray", emoji: "🎉", name: "hooray" },
  { content: "confused", emoji: "😕", name: "confused" },
  { content: "heart", emoji: "❤️", name: "heart" },
  { content: "rocket", emoji: "🚀", name: "rocket" },
  { content: "eyes", emoji: "👀", name: "eyes" },
];
const given = computed(() => ALL.filter((r) => (props.counts[r.content] ?? 0) > 0));
const open = ref(false);
const mine = (c: ReactionContent) => props.viewer.includes(c);
function pick(c: ReactionContent) {
  open.value = false;
  emit("toggle", c, !mine(c));
}
</script>

<template>
  <div class="reactions">
    <button
      v-for="r in given"
      :key="r.content"
      type="button"
      class="reaction"
      :class="{ mine: mine(r.content) }"
      :aria-pressed="mine(r.content)"
      :disabled="!canReact"
      :aria-label="`${r.name}: ${counts[r.content]}`"
      @click="emit('toggle', r.content, !mine(r.content))"
    >
      <span aria-hidden="true">{{ r.emoji }}</span>{{ counts[r.content] }}
    </button>
    <div v-if="canReact" class="add">
      <button type="button" class="reaction" :aria-expanded="open" aria-label="Add a reaction" @click="open = !open">
        <span aria-hidden="true">☺+</span>
      </button>
      <div v-if="open" class="picker" role="menu">
        <button v-for="r in ALL" :key="r.content" type="button" role="menuitemcheckbox" :aria-checked="mine(r.content)" :aria-label="r.name" :title="r.name" @click="pick(r.content)">
          {{ r.emoji }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.reactions {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-1);
}

.reaction {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  height: 26px;
  padding: 0 8px;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-pill);
  background: var(--color-surface-page);
  color: var(--color-text-secondary);
  font: inherit;
  font-size: var(--font-size-sm);
  cursor: pointer;
}

.reaction.mine {
  border-color: var(--color-accent-border);
  color: var(--color-text-strong);
  font-weight: var(--font-weight-semibold);
}

.reaction:disabled {
  cursor: default;
}

.add {
  position: relative;
}

.picker {
  position: absolute;
  z-index: 10;
  bottom: 30px;
  left: 0;
  display: flex;
  padding: 4px;
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-page);
  box-shadow: var(--shadow-popover);
}

.picker button {
  width: 32px;
  height: 32px;
  border: 0;
  border-radius: var(--radius-default);
  background: none;
  font-size: 16px;
  cursor: pointer;
}

.picker button:hover,
.picker button[aria-checked="true"] {
  background: var(--color-surface-inset);
}
</style>
