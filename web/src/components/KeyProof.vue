<script setup lang="ts">
// Proving a signing key is yours: Hagane gives a challenge, you sign it
// with the key, and paste the signature. Used to add a key, and to confirm
// one added before Hagane asked for proof. The challenge works once, for
// ten minutes; a refused signature leaves it open to try again.
import { computed, onMounted, ref } from "vue";
import { api } from "@/api/client";
import CopyLine from "@/components/CopyLine.vue";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { proofCommand, signatureKind } from "@/lib/keyproof";

const props = defineProps<{ kind: "ssh" | "gpg"; keyId?: string | undefined; busy: boolean; action: string; idPrefix: string }>();
const emit = defineEmits<{ proof: [challenge: string, signature: string]; cancel: [] }>();
const token = ref("");
const expires = ref(0);
const signature = ref("");
const error = ref("");
const getting = ref(false);
const now = ref(Date.now());
async function fresh() {
  getting.value = true;
  error.value = "";
  try {
    const c = await call(api.POST("/user/signing-keys/challenge", {}));
    token.value = c.token;
    expires.value = Date.parse(c.expires_at);
    now.value = Date.now();
  } catch (e) {
    error.value = failure(e);
  } finally {
    getting.value = false;
  }
}
onMounted(fresh);
const command = computed(() => (token.value ? proofCommand(props.kind, token.value, props.keyId) : ""));
const pasted = computed(() => signatureKind(signature.value));
const mismatch = computed(() =>
  pasted.value && pasted.value !== props.kind
    ? `That's ${pasted.value === "ssh" ? "an SSH" : "an OpenPGP"} signature; this is ${props.kind === "ssh" ? "an SSH" : "a GPG"} key.`
    : "",
);
function submit() {
  now.value = Date.now();
  if (now.value >= expires.value) {
    error.value = "That challenge has expired. Sign the new one.";
    signature.value = "";
    void fresh();
    return;
  }
  emit("proof", token.value, signature.value.trim());
}
</script>

<template>
  <div class="stack-sm" role="group" :aria-labelledby="`${idPrefix}-proof-h`">
    <p :id="`${idPrefix}-proof-h`" class="small">
      <strong>Show the key is yours</strong>: sign this challenge with it, and paste the signature. It works once, for ten minutes.
    </p>
    <p v-if="getting" class="small secondary">Getting a challenge…</p>
    <template v-else-if="token">
      <CopyLine :label="kind === 'ssh' ? 'The command that signs the challenge with your SSH key' : 'The command that signs the challenge with your GPG key'" :text="command" />
      <p class="small secondary help">
        <template v-if="kind === 'ssh'">Give <span class="mono">-f</span> the private key that goes with this public key: the .pub file's path without .pub.</template>
        <template v-else-if="!keyId">Put your key's id in place of <span class="mono">&lt;key id&gt;</span>, as <span class="mono">gpg --list-secret-keys --keyid-format long</span> shows it.</template>
      </p>
      <div class="field">
        <label :for="`${idPrefix}-sig`">Signature</label>
        <textarea
          :id="`${idPrefix}-sig`"
          v-model="signature"
          class="input mono"
          rows="6"
          required
          spellcheck="false"
          autocomplete="off"
          :placeholder="kind === 'ssh' ? '-----BEGIN SSH SIGNATURE-----' : '-----BEGIN PGP SIGNATURE-----'"
          :aria-invalid="mismatch ? 'true' : undefined"
          :aria-describedby="`${idPrefix}-sig-help`"
        />
        <p :id="`${idPrefix}-sig-help`" class="help small" :class="mismatch ? 'text-danger' : 'secondary'">
          {{ mismatch || "Everything the command printed, from the BEGIN line to the END line." }}
        </p>
      </div>
    </template>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <div class="form-actions">
      <button type="button" class="btn btn-primary" :disabled="busy || getting || !token || !signature.trim() || !!mismatch" @click="submit">{{ action }}</button>
      <button type="button" class="btn" :disabled="getting" @click="fresh">New challenge</button>
      <button type="button" class="btn" @click="emit('cancel')">Cancel</button>
    </div>
  </div>
</template>

<style scoped>
.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}
</style>
