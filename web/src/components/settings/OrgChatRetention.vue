<script setup lang="ts">
// Org settings › General: how long the org keeps chat messages, separately
// for its channels and its threads. Kept for ever by default; a number of
// days deletes messages, their edits and attachments, unless a legal hold
// keeps their conversation.
import { ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import ChatRetentionChoice from "@/components/settings/ChatRetentionChoice.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ org: string }>();
const params = () => ({ params: { path: { org: props.org } } });
const channels = ref<number | null>(null);
const threads = ref<number | null>(null);
const saved = useLoad(
  () => props.org,
  async () => {
    const s = await call(api.GET("/orgs/{org}/chat-retention", params()));
    channels.value = s.channel_days ?? null;
    threads.value = s.thread_days ?? null;
    return s;
  },
);
const form = ref({ busy: false, error: "", done: false });
const changed = () => channels.value !== (saved.data?.channel_days ?? null) || threads.value !== (saved.data?.thread_days ?? null);
async function save() {
  const shorter = [channels.value, threads.value].some((d) => d != null);
  if (shorter && !confirm("Messages older than this are deleted for good at the next round, deleted ones included, unless a legal hold keeps them. Save?")) return;
  form.value = { busy: true, error: "", done: false };
  try {
    saved.data = await call(api.PUT("/orgs/{org}/chat-retention", { ...params(), body: { channel_days: channels.value, thread_days: threads.value } }));
    form.value.done = true;
  } catch (e) {
    form.value.error = failure(e);
  } finally {
    form.value.busy = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="ocr-h">
    <h2 id="ocr-h" class="box-header h">Chat retention</h2>
    <ErrorState v-if="saved.error" :error="saved.error" />
    <form v-else-if="saved.data" @submit.prevent="save">
      <fieldset class="pad stack-sm plain" :disabled="form.busy">
        <legend class="sr-only">How long the organization keeps chat messages</legend>
        <ChatRetentionChoice id="ocr-threads" v-model="threads" label="Threads on issues and pull requests" help="Counted from when each message was written." />
        <ChatRetentionChoice id="ocr-channels" v-model="channels" label="Channels" help="Counted from when each message was written." />
        <p class="small secondary">
          Deleting takes a message's edits, reactions and attachments with it, deleted messages included, and applies to what exists already. A legal hold on the enterprise, this
          organization, the repository or anyone who wrote in a conversation keeps all of it.
        </p>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="!changed()">Save</button>
          <span v-if="form.done" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
      </fieldset>
    </form>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}
</style>
