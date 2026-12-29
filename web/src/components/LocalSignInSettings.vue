<script setup lang="ts">
// A local account's own password and authenticator app
// (docs/design/local-accounts.md §2), in Settings › Passkeys: adding a
// password with an app to sign in with besides passkeys, changing it,
// replacing the app, making new recovery codes, and removing the
// password. Owners, and enterprises that take passkeys only, have none.
// Each change asks for a recent sign-in, and for your passkey if you have
// one, through the step-up and passkey dialogs.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RecoveryCodes from "@/components/RecoveryCodes.vue";
import RelTime from "@/components/RelTime.vue";
import TotpSetup from "@/components/TotpSetup.vue";
import type { components } from "@/api/schema";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { session } from "@/lib/session";

type Totp = components["schemas"]["LocalTotpRegistration"];

const emit = defineEmits<{ changed: [] }>();
const round = ref(0);
const creds = useLoad(() => `${session.user?.login}#local-credentials#${round.value}`, () => call(api.GET("/user/local-credentials")));
const busy = ref(false);
const error = ref("");
const saved = ref("");
// What's open: adding a password, changing it, or a new app.
const open = ref<"" | "add" | "change" | "app" | "remove">("");
const totp = ref<Totp>();
const current = ref("");
const password = ref("");
const again = ref("");
const code = ref("");
const codes = ref<string[]>();
const allowed = computed(() => !!creds.data && creds.data.local && !creds.data.owner && creds.data.local_credentials === "passkey_or_password");

function reset() {
  open.value = "";
  totp.value = undefined;
  current.value = password.value = again.value = code.value = "";
}

async function run(f: () => Promise<string>) {
  busy.value = true;
  error.value = saved.value = "";
  try {
    saved.value = await f();
    round.value++;
    emit("changed");
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

async function begin(what: "add" | "app") {
  codes.value = undefined;
  await run(async () => {
    totp.value = await call(api.POST("/user/local-credentials/totp-registrations"));
    open.value = what;
    return "";
  });
}

const add = () =>
  run(async () => {
    if (password.value !== again.value) throw new Error("The two passwords aren't the same.");
    const r = await call(api.PUT("/user/local-credentials/password", { body: { password: password.value, totp_code: code.value.trim() } }));
    codes.value = r.new_recovery_codes;
    reset();
    return "Your password and authenticator app are set up.";
  });
const change = () =>
  run(async () => {
    if (password.value !== again.value) throw new Error("The two passwords aren't the same.");
    await call(api.PUT("/user/local-credentials/password", { body: { password: password.value, current_password: current.value } }));
    reset();
    return "Your password is changed.";
  });
const confirmApp = () =>
  run(async () => {
    await call(api.PUT("/user/local-credentials/totp", { body: { totp_code: code.value.trim() } }));
    reset();
    return "Your new authenticator app replaces the old one.";
  });
const newCodes = () =>
  run(async () => {
    const r = await call(api.POST("/user/local-credentials/recovery-codes"));
    codes.value = r.new_recovery_codes;
    return "";
  });
const remove = () =>
  run(async () => {
    await done(api.DELETE("/user/local-credentials/password"));
    reset();
    codes.value = undefined;
    return "Your password is removed: you sign in with your passkeys.";
  });
</script>

<template>
  <section v-if="creds.error || (creds.data && creds.data.local)" class="box" aria-labelledby="lp-h">
    <header class="box-header"><h3 id="lp-h" class="h">Password and authenticator app</h3></header>
    <ErrorState v-if="creds.error" :error="creds.error" />
    <Loading v-else-if="!creds.data" />
    <template v-else>
      <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
      <p v-if="saved" class="box-row flash" role="status">{{ saved }}</p>
      <div v-if="codes" class="box-row"><RecoveryCodes :login="session.user?.login ?? ''" :codes="codes" /></div>

      <p v-if="creds.data.owner" class="box-row secondary">As an owner of your enterprise, you sign in with passkeys only, which can't be phished.</p>
      <p v-else-if="creds.data.local_credentials !== 'passkey_or_password'" class="box-row secondary">
        Your enterprise's local accounts sign in with passkeys only<template v-if="creds.data.password">: your password doesn't work while that's so</template>.
      </p>

      <template v-if="creds.data.password">
        <div class="box-row stack">
          <p>
            You sign in with a password and an authenticator app<template v-if="creds.data.passkeys">, or a passkey</template>.
            <template v-if="creds.data.password_changed_at">Password changed <RelTime :at="creds.data.password_changed_at" />;</template>
            {{ creds.data.recovery_codes }} recovery code{{ creds.data.recovery_codes === 1 ? "" : "s" }} left.
          </p>
          <p v-if="creds.data.recovery_codes <= 3" class="small text-danger">Few recovery codes are left: make new ones.</p>
          <div v-if="allowed && !open" class="field-row">
            <button type="button" class="btn btn-small" @click="open = 'change'">Change your password</button>
            <button type="button" class="btn btn-small" :disabled="busy" @click="begin('app')">Use another authenticator app</button>
            <button type="button" class="btn btn-small" :disabled="busy" @click="newCodes">Make new recovery codes</button>
            <button type="button" class="btn btn-small" :disabled="!creds.data.passkeys" :title="creds.data.passkeys ? '' : 'Add a passkey first: it would be your only way in'" @click="open = 'remove'">
              Remove your password
            </button>
          </div>
        </div>
        <form v-if="open === 'change'" class="box-row stack" @submit.prevent="change">
          <input type="text" name="username" :value="session.user?.login" autocomplete="username" hidden />
          <label class="field">
            <span class="small">Your password now</span>
            <input v-model="current" class="input" type="password" required maxlength="256" autocomplete="current-password" />
          </label>
          <label class="field">
            <span class="small">New password: 12 characters or more, not one of your last 5</span>
            <input v-model="password" class="input" type="password" required minlength="12" maxlength="256" autocomplete="new-password" />
          </label>
          <label class="field">
            <span class="small">The new password again</span>
            <input v-model="again" class="input" type="password" required minlength="12" maxlength="256" autocomplete="new-password" />
          </label>
          <div class="field-row">
            <button type="submit" class="btn btn-primary" :disabled="busy">Change it</button>
            <button type="button" class="btn" @click="reset">Cancel</button>
          </div>
        </form>
        <form v-if="open === 'app' && totp" class="box-row stack" @submit.prevent="confirmApp">
          <TotpSetup :secret="totp.secret" :uri="totp.uri" :qr="totp.qr" />
          <label class="field">
            <span class="small">The code your new app shows</span>
            <input v-model="code" class="input" required inputmode="numeric" autocomplete="one-time-code" pattern="[0-9 ]{6,7}" maxlength="7" />
          </label>
          <div class="field-row">
            <button type="submit" class="btn btn-primary" :disabled="busy">Use this app</button>
            <button type="button" class="btn" @click="reset">Cancel</button>
          </div>
        </form>
        <div v-if="open === 'remove'" class="box-row stack">
          <p class="small">Your password, authenticator app and recovery codes go: you sign in with your passkeys only.</p>
          <div class="field-row">
            <button type="button" class="btn btn-danger" :disabled="busy" @click="remove">Remove them</button>
            <button type="button" class="btn" @click="reset">Cancel</button>
          </div>
        </div>
      </template>

      <template v-else-if="allowed">
        <div v-if="open !== 'add'" class="box-row stack">
          <p class="secondary">
            You sign in with your passkeys. You may add a password with an authenticator app as well, for a device without your passkeys: it
            can be phished, so a passkey is the better way in.
          </p>
          <div><button type="button" class="btn btn-small" :disabled="busy" @click="begin('add')">Add a password</button></div>
        </div>
        <form v-else-if="totp" class="box-row stack" @submit.prevent="add">
          <TotpSetup :secret="totp.secret" :uri="totp.uri" :qr="totp.qr" />
          <input type="text" name="username" :value="session.user?.login" autocomplete="username" hidden />
          <label class="field">
            <span class="small">Password: 12 characters or more; a phrase is easiest</span>
            <input v-model="password" class="input" type="password" required minlength="12" maxlength="256" autocomplete="new-password" />
          </label>
          <label class="field">
            <span class="small">The password again</span>
            <input v-model="again" class="input" type="password" required minlength="12" maxlength="256" autocomplete="new-password" />
          </label>
          <label class="field">
            <span class="small">The code your authenticator app shows</span>
            <input v-model="code" class="input" required inputmode="numeric" autocomplete="one-time-code" pattern="[0-9 ]{6,7}" maxlength="7" />
          </label>
          <div class="field-row">
            <button type="submit" class="btn btn-primary" :disabled="busy">Set them up</button>
            <button type="button" class="btn" @click="reset">Cancel</button>
          </div>
        </form>
      </template>
    </template>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

p {
  margin: 0;
}
</style>
