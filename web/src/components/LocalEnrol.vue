<script setup lang="ts">
// Enrolling with a local account's invitation (docs/design/local-accounts.md
// §3): whose it is, then how it will sign in. A new passkey, discoverable
// and verified; or, where the enterprise allows it and the account isn't
// an owner's, a password with an authenticator app (TOTP), which gives it
// recovery codes, shown once. Either makes the account (or, for a reset,
// replaces its credentials and signs it out everywhere) and signs in.
import { onMounted, ref, watch } from "vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RecoveryCodes from "@/components/RecoveryCodes.vue";
import RelTime from "@/components/RelTime.vue";
import TotpSetup from "@/components/TotpSetup.vue";
import { passkeyFailure } from "@/lib/localaccounts";
import { beginInvitationTotp, enrol, enrolPassword, readInvitation, type LocalInvitation, type TotpSetup as Totp } from "@/lib/localSignIn";
import { passkeysSupported } from "@/lib/passkeys";

const props = defineProps<{ provider: string; token: string }>();
const inv = ref<LocalInvitation>();
const error = ref("");
const busy = ref(false);
const name = ref("");
const method = ref<"passkey" | "password">("passkey");
const totp = ref<Totp>();
const password = ref("");
const again = ref("");
const code = ref("");
const codes = ref<string[]>();

onMounted(async () => {
  try {
    inv.value = await readInvitation(props.provider, props.token);
    if (!passkeysSupported() && inv.value.password) method.value = "password";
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

// Choosing a password sets up its authenticator app first.
watch(method, (m) => {
  if (m === "password") void beginTotp();
});

async function beginTotp() {
  if (totp.value) return;
  busy.value = true;
  error.value = "";
  try {
    totp.value = await beginInvitationTotp(props.provider, props.token);
  } catch (e) {
    error.value = passkeyFailure(e);
  } finally {
    busy.value = false;
  }
}

async function createWithPassword() {
  if (password.value !== again.value) {
    error.value = "The two passwords aren't the same.";
    return;
  }
  busy.value = true;
  error.value = "";
  try {
    codes.value = await enrolPassword(props.provider, props.token, password.value, code.value.trim());
  } catch (e) {
    error.value = passkeyFailure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <Loading v-if="!inv && !error" />
    <template v-else-if="inv && codes">
      <p>You're signed in as <strong>{{ inv.login }}</strong>.</p>
      <RecoveryCodes :login="inv.login" :codes="codes" />
      <!-- A full load: the page is now the new account's. -->
      <a href="/" class="btn btn-primary provider">I've kept them: continue</a>
    </template>
    <template v-else-if="inv">
      <p v-if="inv.reset">
        This sets up <strong>{{ inv.login }}</strong> again. What you set up now replaces its passkeys and password, and every session of the
        account is signed out.
      </p>
      <p v-else>
        You're invited to Hagane as <strong>{{ inv.login }}</strong><template v-if="inv.owner">, an owner of the enterprise</template>.
        <template v-if="inv.password">Sign in with a passkey (your device's, a security key, or your password manager's), or a password with an authenticator app.</template>
        <template v-else>Sign-in is with a passkey: your device's, a security key, or your password manager's.</template>
      </p>
      <p class="small secondary">The invitation works once, until <RelTime :at="inv.expires_at" />.</p>

      <div v-if="inv.password" class="choice" role="radiogroup" aria-label="How you'll sign in">
        <label><input v-model="method" type="radio" value="passkey" /> A passkey (recommended: it can't be phished)</label>
        <label><input v-model="method" type="radio" value="password" /> A password and an authenticator app</label>
      </div>

      <template v-if="method === 'passkey'">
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
      <template v-else>
        <Loading v-if="!totp && busy" />
        <form v-else-if="totp" class="stack" @submit.prevent="createWithPassword">
          <TotpSetup :secret="totp.secret" :uri="totp.uri" :qr="totp.qr" />
          <input type="text" name="username" :value="inv.login" autocomplete="username" hidden />
          <label class="stack-tight">
            <span class="small">Password: 12 characters or more; a phrase is easiest</span>
            <input v-model="password" class="input" type="password" required minlength="12" maxlength="256" autocomplete="new-password" />
          </label>
          <label class="stack-tight">
            <span class="small">The password again</span>
            <input v-model="again" class="input" type="password" required minlength="12" maxlength="256" autocomplete="new-password" />
          </label>
          <label class="stack-tight">
            <span class="small">The code your authenticator app shows</span>
            <input v-model="code" class="input" required inputmode="numeric" autocomplete="one-time-code" pattern="[0-9 ]{6,7}" maxlength="7" />
          </label>
          <button type="submit" class="btn btn-primary provider" :disabled="busy">Set it up and sign in</button>
        </form>
      </template>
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

.choice {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}
</style>
