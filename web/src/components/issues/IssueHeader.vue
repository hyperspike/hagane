<script setup lang="ts">
// An issue's or pull request's title (editable where allowed), its state
// badge and a line under it; the page fills both through slots.
import { ref } from "vue";
import type { Thread } from "@/lib/thread";
import ConfidentialTag from "./ConfidentialTag.vue";

const props = defineProps<{ t: Thread }>();
const editing = ref(false);
const title = ref("");
function start() {
  title.value = props.t.issue.data!.title;
  editing.value = true;
}
async function save() {
  await props.t.update({ title: title.value.trim() });
  if (!props.t.error) editing.value = false;
}
</script>

<template>
  <header class="issue-head">
    <form v-if="editing" class="title-edit" @submit.prevent="save">
      <label for="it-title" class="sr-only">Title</label>
      <input id="it-title" v-model="title" class="input" maxlength="256" required />
      <button type="submit" class="btn btn-primary" :disabled="t.busy || !title.trim()">Save</button>
      <button type="button" class="btn" @click="editing = false">Cancel</button>
    </form>
    <div v-else class="title-row">
      <h1 class="h">{{ t.issue.data!.title }} <span class="muted num">#{{ t.issue.data!.number }}</span></h1>
      <button v-if="t.issue.data!.viewer_can.edit" type="button" class="btn btn-small" @click="start">Edit</button>
    </div>
    <div class="sub">
      <slot name="badge" />
      <ConfidentialTag v-if="t.issue.data!.confidential" />
      <slot name="sub" />
      <span v-if="t.issue.data!.locked" class="tag tag-outline">Locked</span>
    </div>
    <slot />
  </header>
</template>

<style scoped>
.issue-head {
  margin-bottom: var(--space-4);
}

.title-row,
.title-edit {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
}

.title-edit .input {
  flex: 1;
}

.h {
  flex: 1;
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: var(--font-weight-regular);
}

.num {
  font-weight: var(--font-weight-regular);
}

.sub {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
  margin: var(--space-2) 0 0;
}
</style>
