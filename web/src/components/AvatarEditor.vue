<script setup lang="ts">
// Change or remove a picture: your own on your profile, an org's for its
// owners. The server checks the file; this only stops what it would refuse
// for size before sending it.
import { ref } from "vue";
import { ACCEPT, MAX_BYTES, removeAvatar, setAvatar, type AvatarTarget } from "@/lib/avatars";
import { ApiError } from "@/lib/load";

const props = defineProps<{ target: AvatarTarget; has: boolean }>();
const emit = defineEmits<{ changed: [url: string | undefined] }>();
const input = ref<HTMLInputElement>();
const busy = ref(false);
const error = ref("");

async function run(f: () => Promise<string | undefined>) {
  busy.value = true;
  error.value = "";
  try {
    emit("changed", await f());
  } catch (e) {
    error.value = e instanceof ApiError ? e.message : "Couldn't change the picture.";
  } finally {
    busy.value = false;
  }
}

function picked() {
  const file = input.value?.files?.[0];
  if (input.value) input.value.value = "";
  if (!file) return;
  if (file.size > MAX_BYTES) {
    error.value = "The image is over 5 MiB.";
    return;
  }
  void run(() => setAvatar(props.target, file));
}
</script>

<template>
  <div class="avatar-editor">
    <input ref="input" type="file" :accept="ACCEPT" class="sr-only" tabindex="-1" aria-hidden="true" @change="picked" />
    <button type="button" class="btn btn-small" :disabled="busy" @click="input?.click()">{{ busy ? "Saving…" : "Change picture" }}</button>
    <button v-if="has" type="button" class="btn btn-small" :disabled="busy" @click="run(async () => (await removeAvatar(target), undefined))">Remove</button>
    <p v-if="error" class="error small" role="alert">{{ error }}</p>
  </div>
</template>

<style scoped>
.avatar-editor {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.error {
  flex-basis: 100%;
  margin: 0;
  color: var(--color-diff-stat-del);
}
</style>
