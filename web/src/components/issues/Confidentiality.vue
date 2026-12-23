<script setup lang="ts">
// The sidebar's word on who sees the issue, and the change either way,
// confirmed with what it does.
import { computed, ref, watch } from "vue";
import Icon from "@/components/Icon.vue";
import { publishing } from "@/lib/confidential";
import type { Thread } from "@/lib/thread";

const props = defineProps<{ t: Thread }>();
const i = computed(() => props.t.issue.data!);
const asking = ref(false);
watch(() => [i.value.id, i.value.confidential], () => (asking.value = false));
async function change() {
  await props.t.update({ confidential: !i.value.confidential });
}
</script>

<template>
  <section class="side-section" aria-labelledby="s-confidential">
    <h2 id="s-confidential" class="h2">Confidentiality</h2>
    <p class="small secondary">
      <template v-if="i.confidential">Confidential: seen by its author, its assignees and people who can read confidential issues here. Pull requests can't be confidential, so a fix pushed here is seen by everyone who can read this repository.</template>
      <template v-else>Seen by everyone who can read this repository.</template>
    </p>
    <template v-if="i.viewer_can.set_confidential">
      <p v-if="!asking">
        <button type="button" class="btn btn-small" @click="asking = true">
          <Icon :name="i.confidential ? 'eye' : 'eye-closed'" />{{ i.confidential ? "Make public…" : "Make confidential…" }}
        </button>
      </p>
      <div v-else class="ask" role="group" aria-label="Confirm the change">
        <p class="small">
          <template v-if="i.confidential">{{ publishing(i.comments) }}</template>
          <template v-else>Others who can read this repository will no longer find it. Emails and webhooks already sent can't be taken back.</template>
        </p>
        <div class="field-row">
          <button type="button" class="btn btn-small" :class="i.confidential ? 'btn-danger' : 'btn-primary'" :disabled="t.busy" @click="change">
            {{ i.confidential ? "Make public" : "Make confidential" }}
          </button>
          <button type="button" class="btn btn-small" @click="asking = false">Cancel</button>
        </div>
      </div>
    </template>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

p {
  margin: 0;
}

.ask {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}
</style>
