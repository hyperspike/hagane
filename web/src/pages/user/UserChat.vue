<script setup lang="ts">
// Your settings › Chat: how chat behaves for you, on every device.
import { ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { chatSettings } from "@/lib/chat";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Settings = components["schemas"]["ChatSettings"];
const chosen = ref<Settings>({ enter_sends: true, inline_images: true, chat_off: false });
const saved = useLoad(
  () => "chat",
  async () => {
    const s = await call(api.GET("/user/chat/settings"));
    chosen.value = { ...s };
    return s;
  },
);
const form = ref({ busy: false, error: "", done: false });
async function save() {
  form.value = { busy: true, error: "", done: false };
  try {
    saved.data = await call(api.PUT("/user/chat/settings", { body: chosen.value }));
    chatSettings.value = saved.data;
    form.value.done = true;
  } catch (e) {
    form.value.error = failure(e);
  } finally {
    form.value.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <h2 class="title">Chat</h2>
    <ErrorState v-if="saved.error" :error="saved.error" />
    <Loading v-else-if="!saved.data" />
    <form v-else class="box" aria-labelledby="uc-h" @submit.prevent="save">
      <h3 id="uc-h" class="box-header h">Chat in issues and pull requests</h3>
      <fieldset class="pad stack-sm plain" :disabled="form.busy">
        <label class="choice">
          <input v-model="chosen.enter_sends" type="checkbox" />
          <span>Enter sends a message<span class="help small secondary">Otherwise Ctrl+Enter sends, and Enter starts a new line.</span></span>
        </label>
        <label class="choice">
          <input v-model="chosen.inline_images" type="checkbox" />
          <span>Show images in messages<span class="help small secondary">Otherwise only links to them.</span></span>
        </label>
        <label class="choice">
          <input v-model="chosen.chat_off" type="checkbox" />
          <span>Hide chat<span class="help small secondary">Issues and pull requests show only their comments. Others can still message in their threads.</span></span>
        </label>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary">Save</button>
          <span v-if="form.done" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}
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

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  font-weight: normal;
}

.help {
  display: block;
}
</style>
