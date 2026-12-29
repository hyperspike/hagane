<script setup lang="ts">
// Recovery codes made just now: shown once, to keep somewhere safe
// (docs/design/local-accounts.md §2).
import { computed } from "vue";
import CopyBlock from "@/components/CopyBlock.vue";
import { recoveryCodesText } from "@/lib/localaccounts";

const props = defineProps<{ login: string; codes: string[] }>();
const text = computed(() => recoveryCodesText(props.login, window.location.host, props.codes));
const download = computed(() => `data:text/plain;charset=utf-8,${encodeURIComponent(text.value)}`);
</script>

<template>
  <div class="stack">
    <p class="small">
      <strong>Keep these recovery codes somewhere safe, such as your password manager.</strong> Each works once, with your password, in place of
      a code from your authenticator app, if you lose it. They aren't shown again.
    </p>
    <CopyBlock label="Recovery codes" :text="codes.join('\n')" />
    <p class="small"><a :href="download" download="hagane-recovery-codes.txt">Download them as a file</a></p>
  </div>
</template>

<style scoped>
p {
  margin: 0;
}
</style>
