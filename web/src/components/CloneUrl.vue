<script setup lang="ts">
// The repository's HTTPS clone URL, to copy, when the forge serves git
// over HTTPS. Signed in, it links to making a token for the password.
import { ref } from "vue";
import Icon from "./Icon.vue";
import { session } from "@/lib/session";

defineProps<{ url: string }>();
const copied = ref(false);
async function copy(url: string) {
  await navigator.clipboard.writeText(url);
  copied.value = true;
  setTimeout(() => (copied.value = false), 2000);
}
</script>

<template>
  <div class="clone">
    <label for="clone-url" class="small strong">HTTPS</label>
    <input id="clone-url" :value="url" class="input mono small url" readonly @focus="($event.target as HTMLInputElement).select()" />
    <button type="button" class="btn btn-small" aria-label="Copy the clone URL" @click="copy(url)"><Icon name="copy" />{{ copied ? "Copied" : "Copy" }}</button>
    <RouterLink v-if="session.user?.kind === 'user'" :to="{ name: 'user-git' }" class="small">Get a password</RouterLink>
  </div>
</template>

<style scoped>
.clone {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin-left: auto;
}

.url {
  width: 340px;
  max-width: 40vw;
}
</style>
