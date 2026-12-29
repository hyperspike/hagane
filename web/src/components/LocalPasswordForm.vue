<script setup lang="ts">
// A local account's password sign-in (docs/design/local-accounts.md §6):
// the login, the password and a code from the authenticator app, or a
// recovery code, in one form. The server's refusal never says which was
// wrong; after a few it asks the account to wait.
import { ref } from "vue";
import { passkeyFailure } from "@/lib/localaccounts";
import { passwordSignIn } from "@/lib/localSignIn";

const props = defineProps<{ provider: string; returnTo: string; stepUp: boolean; login?: string | undefined }>();
const login = ref(props.login ?? "");
const password = ref("");
const code = ref("");
const busy = ref(false);
const error = ref("");

async function submit() {
  busy.value = true;
  error.value = "";
  try {
    const to = await passwordSignIn(props.provider, login.value.trim(), password.value, code.value.trim(), props.returnTo, props.stepUp);
    // A full load drops every answer cached for whoever was here before.
    window.location.assign(to);
  } catch (e) {
    error.value = passkeyFailure(e);
    code.value = "";
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <form class="stack" @submit.prevent="submit">
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <label class="field">
      <span class="small">Login</span>
      <input v-model="login" class="input" required maxlength="100" autocomplete="username" :readonly="stepUp && !!props.login" />
    </label>
    <label class="field">
      <span class="small">Password</span>
      <input v-model="password" class="input" type="password" required maxlength="256" autocomplete="current-password" />
    </label>
    <label class="field">
      <span class="small">Code from your authenticator app, or a recovery code</span>
      <input v-model="code" class="input" required maxlength="20" autocomplete="one-time-code" spellcheck="false" />
    </label>
    <button type="submit" class="btn btn-primary provider" :disabled="busy">{{ stepUp ? "Confirm" : "Sign in" }}</button>
  </form>
</template>

<style scoped>
p {
  margin: 0;
}

.field {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.provider {
  width: 100%;
  justify-content: center;
  height: 38px;
}
</style>
