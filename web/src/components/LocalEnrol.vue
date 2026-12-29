<script setup lang="ts">
// Enrolling with a local account's invitation (docs/design/local-accounts.md
// §3): whose it is, then a new passkey, discoverable and verified, which
// makes the account (or, for a reset, replaces its passkeys and signs it
// out everywhere) and signs in.
import { onMounted, ref } from "vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { passkeyFailure } from "@/lib/localaccounts";
import { enrol, readInvitation, type LocalInvitation } from "@/lib/localSignIn";
import { passkeysSupported } from "@/lib/passkeys";

const props = defineProps<{ provider: string; token: string }>();
const inv = ref<LocalInvitation>();
const error = ref("");
const busy = ref(false);
const name = ref("");

onMounted(async () => {
  try {
    inv.value = await readInvitation(props.provider, props.token);
  } catch (e) {
    error.value = passkeyFailure(e);
  }
});

async function create() {
  if (!inv.value) return;
  busy.value = true;
  error.value = "";
  try {
    await enrol(props.provider, props.token, inv.value, name.value.trim());
    // A full load: the page is now the new account's.
    window.location.assign("/");
  } catch (e) {
    error.value = passkeyFailure(e);
    // The ceremony is used: begin another for a second try.
    try {
      inv.value = await readInvitation(props.provider, props.token);
    } catch {
      inv.value = undefined;
    }
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <Loading v-if="!inv && !error" />
    <template v-else-if="inv">
      <p v-if="inv.reset">
        This sets up <strong>{{ inv.login }}</strong> again. Your new passkey replaces the old ones, and every session of the account is signed
        out.
      </p>
      <p v-else>
        You're invited to Hagane as <strong>{{ inv.login }}</strong><template v-if="inv.owner">, an owner of the enterprise</template>. Sign-in
        is with a passkey: your device's, a security key, or your password manager's.
      </p>
      <p class="small secondary">The invitation works once, until <RelTime :at="inv.expires_at" />.</p>
      <p v-if="!passkeysSupported()" class="text-danger" role="alert">This browser can't use passkeys: open the link in one that can.</p>
      <form class="stack" @submit.prevent="create">
        <label class="stack-tight">
          <span class="small">Name for the passkey (optional)</span>
          <input v-model="name" class="input" maxlength="64" placeholder="Passkey" autocomplete="off" />
        </label>
        <button type="submit" class="btn btn-primary provider" :disabled="busy || !passkeysSupported()">
          <Icon name="passkey-fill" />Create a passkey and sign in
        </button>
      </form>
    </template>
  </div>
</template>

<style scoped>
p {
  margin: 0;
}

.provider {
  width: 100%;
  justify-content: center;
  height: 38px;
}

.stack-tight {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}
</style>
