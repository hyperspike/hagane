<script setup lang="ts">
// A composer's saved replies: a menu to filter and pick one, which goes in
// at the caret. Your settings › Saved replies manages them.
import { computed, nextTick, ref } from "vue";
import Icon from "./Icon.vue";
import { matching, type SavedReply } from "@/lib/savedReplies";
import { loadSavedReplies, savedReplies } from "@/lib/savedRepliesLoad";
import { failure } from "@/lib/mutate";

const emit = defineEmits<{ pick: [body: string] }>();
const open = ref(false);
const q = ref("");
const error = ref("");
const filter = ref<HTMLInputElement>();
const shown = computed(() => matching(savedReplies.value ?? [], q.value));

async function toggle() {
  open.value = !open.value;
  if (!open.value) return;
  q.value = "";
  error.value = "";
  await nextTick();
  filter.value?.focus();
  loadSavedReplies().catch((e) => (error.value = failure(e)));
}
function pick(r: SavedReply) {
  open.value = false;
  emit("pick", r.body);
}
function onKey(e: KeyboardEvent) {
  if (e.key === "Escape") open.value = false;
  else if (e.key === "Enter" && shown.value[0]) {
    e.preventDefault();
    pick(shown.value[0]);
  }
}
</script>

<template>
  <span class="picker">
    <button type="button" class="btn btn-small" :aria-expanded="open" @click="toggle"><Icon name="reply" />Saved replies</button>
    <div v-if="open" class="menu" role="dialog" aria-label="Saved replies" @keydown="onKey">
      <input ref="filter" v-model="q" class="input" type="search" placeholder="Filter saved replies" aria-label="Filter saved replies" />
      <p v-if="error" role="alert" class="text-danger small">{{ error }}</p>
      <p v-else-if="savedReplies && !savedReplies.length" class="note small">You have no saved replies yet.</p>
      <ul v-else class="list">
        <li v-for="r in shown" :key="r.id">
          <button type="button" class="item" @click="pick(r)">
            <strong>{{ r.title }}</strong>
            <span class="note">{{ r.body }}</span>
          </button>
        </li>
      </ul>
      <RouterLink class="small" :to="{ name: 'user-saved-replies' }">Manage saved replies</RouterLink>
    </div>
  </span>
</template>

<style scoped>
.picker {
  position: relative;
}

.menu {
  position: absolute;
  z-index: 20;
  top: calc(100% + 4px);
  left: 0;
  display: grid;
  gap: var(--space-2);
  width: min(360px, 90vw);
  padding: var(--space-2);
  background: var(--color-surface-page);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
}

.list {
  max-height: 260px;
  margin: 0;
  padding: 0;
  overflow-y: auto;
  list-style: none;
}

.item {
  display: grid;
  width: 100%;
  padding: 4px var(--space-2);
  text-align: left;
  background: none;
  border: 0;
  border-radius: var(--radius-default);
  cursor: pointer;
}

.item:hover,
.item:focus-visible {
  background: var(--color-surface-inset);
}

.item .note {
  overflow: hidden;
  color: var(--color-text-secondary);
  text-overflow: ellipsis;
  white-space: nowrap;
}
</style>
