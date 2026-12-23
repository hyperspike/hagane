<script setup lang="ts">
// The repository's clone URLs, to copy: HTTPS when the forge serves git
// over HTTPS, SSH when it names gitdb's SSH door. Signed in, each links to
// what it logs in with: a token for the HTTPS password, an SSH key.
import { computed, ref } from "vue";
import Icon from "./Icon.vue";
import { session } from "@/lib/session";

const props = defineProps<{ https?: string; ssh?: string }>();
const picked = ref<"https" | "ssh">(props.https ? "https" : "ssh");
const url = computed(() => (picked.value === "ssh" ? props.ssh : props.https) ?? "");
const copied = ref(false);
async function copy() {
  await navigator.clipboard.writeText(url.value);
  copied.value = true;
  setTimeout(() => (copied.value = false), 2000);
}
</script>

<template>
  <div class="clone">
    <div v-if="https && ssh" class="btn-group" role="group" aria-label="Clone over">
      <button type="button" class="btn btn-small" :aria-pressed="picked === 'https'" @click="picked = 'https'">HTTPS</button>
      <button type="button" class="btn btn-small" :aria-pressed="picked === 'ssh'" @click="picked = 'ssh'">SSH</button>
    </div>
    <label v-else for="clone-url" class="small strong">{{ https ? "HTTPS" : "SSH" }}</label>
    <input id="clone-url" :value="url" class="input mono small url" readonly :aria-label="`${picked === 'ssh' ? 'SSH' : 'HTTPS'} clone URL`" @focus="($event.target as HTMLInputElement).select()" />
    <button type="button" class="btn btn-small" aria-label="Copy the clone URL" @click="copy"><Icon name="copy" />{{ copied ? "Copied" : "Copy" }}</button>
    <template v-if="session.user?.kind === 'user'">
      <RouterLink v-if="picked === 'https'" :to="{ name: 'user-git' }" class="small">Get a password</RouterLink>
      <RouterLink v-else :to="{ name: 'user-keys' }" class="small">Add an SSH key</RouterLink>
    </template>
  </div>
</template>

<style scoped>
.clone {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin-left: auto;
}

.btn[aria-pressed="true"] {
  border-color: var(--color-accent-border);
  background: var(--color-surface-box-header);
  font-weight: var(--font-weight-semibold);
}

.url {
  width: 340px;
  max-width: 40vw;
}
</style>
