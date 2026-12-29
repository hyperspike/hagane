<script setup lang="ts">
// Enterprise settings › Local accounts (docs/design/local-accounts.md):
// who may have one and what they sign in with (the policy), inviting
// someone, and resetting the account of someone who lost their passkeys
// or authenticator app. Each change asks for your passkey through the
// passkey dialog; with the two-person rule on, another owner's too. An
// owner may invite an owner: beside an identity provider, a break-glass
// one (at most 3). An invitation's link is shown
// once: Hagane keeps only its hash.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import CopyLine from "@/components/CopyLine.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Mode = components["schemas"]["LocalAccountsMode"];
type Credentials = components["schemas"]["LocalCredentialsMode"];
type Invitation = components["schemas"]["LocalInvitation"];

const { slug, can } = useEnterprise();
const round = ref(0);
const policy = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/local-account-policy", { params: { path: { enterprise: slug.value } } })),
);
const mode = ref<Mode>("on");
const creds = ref<Credentials>("passkey_or_password");
watch(
  () => policy.data,
  (p) => {
    if (p) {
      mode.value = p.local_accounts;
      creds.value = p.local_credentials;
    }
  },
  { immediate: true },
);
const invite = ref({ login: "", name: "", email: "", owner: false });
const resetLogin = ref("");
const made = ref<Invitation>();
const busy = ref(false);
const error = ref("");
const saved = ref("");

async function run<T>(f: () => Promise<T>, ok: (v: T) => string) {
  busy.value = true;
  error.value = saved.value = "";
  try {
    saved.value = ok(await f());
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const save = () =>
  run(
    () =>
      call(
        api.PATCH("/enterprises/{enterprise}/local-account-policy", {
          params: { path: { enterprise: slug.value } },
          body: {
            ...(mode.value !== policy.data?.local_accounts ? { local_accounts: mode.value } : {}),
            ...(creds.value !== policy.data?.local_credentials ? { local_credentials: creds.value } : {}),
          },
        }),
      ),
    () => "Saved.",
  );
const sendInvite = () =>
  run(
    () =>
      call(
        api.POST("/enterprises/{enterprise}/local-accounts", {
          params: { path: { enterprise: slug.value } },
          body: { login: invite.value.login.trim(), name: invite.value.name.trim(), email: invite.value.email.trim(), owner: invite.value.owner },
        }),
      ),
    (inv) => {
      made.value = inv;
      invite.value = { login: "", name: "", email: "", owner: false };
      return inv.owner ? `Invited ${inv.login}, to be an owner.` : `Invited ${inv.login}.`;
    },
  );
const sendReset = () =>
  run(
    () => call(api.POST("/enterprises/{enterprise}/local-accounts/{login}/reset", { params: { path: { enterprise: slug.value, login: resetLogin.value.trim() } } })),
    (inv) => {
      made.value = inv;
      resetLogin.value = "";
      return `${inv.login}'s account was reset: they and the other owners were told.`;
    },
  );
</script>

<template>
  <div class="stack">
    <h2 class="title">Local accounts</h2>
    <p class="secondary intro">
      A local account signs in to Hagane itself, with a passkey or a password and an authenticator app, rather than at an identity provider: for an install without one, and for owners
      who must reach Hagane while it is down. Nobody signs up: each is invited, with a link that works once, for 7 days.
    </p>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <p v-if="saved" class="flash" role="status">{{ saved }}</p>

    <section v-if="made" class="box" aria-labelledby="la-made-h">
      <header class="box-header"><h3 id="la-made-h" class="h">The link for {{ made.login }}</h3></header>
      <div class="box-row stack">
        <p class="small">
          Give it to {{ made.login }} only: it {{ made.reset ? "replaces their passkeys and password" : "makes their account" }} once, until
          <RelTime :at="made.expires_at" />.
          <template v-if="made.mailed"> It is being mailed to them too.</template>
          It isn't shown again.
        </p>
        <CopyLine label="Invitation link" :text="made.url" />
      </div>
    </section>

    <section class="box" aria-labelledby="la-policy-h">
      <header class="box-header"><h3 id="la-policy-h" class="h">Who may have one</h3></header>
      <ErrorState v-if="policy.error" :error="policy.error" />
      <Loading v-else-if="!policy.data" />
      <form v-else class="box-row stack" @submit.prevent="save">
        <fieldset class="stack" :disabled="!can('enterprise.idps.write')">
          <legend class="sr-only">Who may have a local account</legend>
          <label><input v-model="mode" type="radio" value="on" /> Anyone the owners invite</label>
          <label><input v-model="mode" type="radio" value="owners" /> The enterprise's owners only, beside their identity provider</label>
          <label><input v-model="mode" type="radio" value="off" /> Nobody: local accounts are disabled, and their sessions end</label>
        </fieldset>
        <fieldset class="stack" :disabled="!can('enterprise.idps.write') || mode === 'off'">
          <legend class="small strong">What they sign in with</legend>
          <label><input v-model="creds" type="radio" value="passkey_or_password" /> A passkey, or a password with an authenticator app</label>
          <label>
            <input v-model="creds" type="radio" value="passkey" /> Passkeys only: passwords stop working at the next sign-in, and accounts with no
            passkey need a reset
          </label>
          <span class="small secondary">Owners always sign in with a passkey, which can't be phished.</span>
        </fieldset>
        <p v-if="policy.data.provider" class="small secondary">They sign in at <code>/login/{{ policy.data.provider }}</code>, on the sign-in page.</p>
        <p v-if="policy.data.break_glass" class="small secondary">
          The enterprise has an identity provider, so owners' local accounts are break-glass: for when it is down or misconfigured. At most
          {{ policy.data.max_owner_accounts }} of them ({{ policy.data.owner_accounts }} now, open invitations counted); each sign-in with one is
          told to every owner, and its session ends within 8 hours.
        </p>
        <div v-if="can('enterprise.idps.write')">
          <button
            type="submit"
            class="btn btn-primary"
            :disabled="busy || (mode === policy.data.local_accounts && creds === policy.data.local_credentials)"
          >
            Save
          </button>
        </div>
      </form>
    </section>

    <section v-if="can('enterprise.idps.write')" class="box" aria-labelledby="la-invite-h">
      <header class="box-header"><h3 id="la-invite-h" class="h">Invite someone</h3></header>
      <form class="box-row stack" @submit.prevent="sendInvite">
        <label class="field">
          <span class="small">Login</span>
          <input v-model="invite.login" class="input" required maxlength="100" pattern="[A-Za-z0-9][A-Za-z0-9._\-]*" autocomplete="off" />
        </label>
        <label class="field">
          <span class="small">Name (optional)</span>
          <input v-model="invite.name" class="input" maxlength="200" autocomplete="off" />
        </label>
        <label class="field">
          <span class="small">Email, to mail the link to (optional)</span>
          <input v-model="invite.email" class="input" type="email" maxlength="254" autocomplete="off" />
        </label>
        <label>
          <input v-model="invite.owner" type="checkbox" />
          An enterprise owner<template v-if="policy.data?.break_glass">: a break-glass owner, who signs in past the identity provider</template>
        </label>
        <div><button type="submit" class="btn btn-primary" :disabled="busy || !invite.login.trim()">Invite</button></div>
      </form>
    </section>

    <section v-if="can('enterprise.idps.write')" class="box" aria-labelledby="la-reset-h">
      <header class="box-header"><h3 id="la-reset-h" class="h">Reset an account</h3></header>
      <form class="box-row stack" @submit.prevent="sendReset">
        <p class="small secondary">
          For someone who lost their passkeys: a new link for their account. Using it replaces every passkey the account has and signs it out
          everywhere; until then nothing changes. Not your own: another owner resets yours.
        </p>
        <label class="field">
          <span class="small">Login</span>
          <input v-model="resetLogin" class="input" required maxlength="100" autocomplete="off" />
        </label>
        <div><button type="submit" class="btn btn-danger" :disabled="busy || !resetLogin.trim()">Reset</button></div>
      </form>
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro,
.box-row p {
  margin: 0;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.field {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  max-width: 28rem;
}

fieldset {
  margin: 0;
  padding: 0;
  border: 0;
}
</style>
