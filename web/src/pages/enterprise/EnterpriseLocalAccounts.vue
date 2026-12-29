<script setup lang="ts">
// Enterprise settings › Local accounts (docs/design/local-accounts.md):
// who may have one and what they sign in with (the policy); the People
// list of accounts, with their last sign-in, to disable, enable or delete
// them (nothing outside Hagane deprovisions one), and the open
// invitations, to revoke; inviting someone, and resetting the account of
// someone who lost their passkeys or authenticator app. Each change asks
// for your passkey through the passkey dialog; with the two-person rule
// on, another owner's too. An owner may invite an owner: beside an
// identity provider, a break-glass one (at most 3). An invitation's link
// is shown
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
type Account = components["schemas"]["LocalAccount"];

const { slug, can } = useEnterprise();
const round = ref(0);
const policy = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/local-account-policy", { params: { path: { enterprise: slug.value } } })),
);
const people = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/local-accounts", { params: { path: { enterprise: slug.value } } })),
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
const account = (login: string) => ({ params: { path: { enterprise: slug.value, login } } });
const disable = (a: Account) => {
  if (!confirm(`Disable ${a.login}? Every session and token they have ends now, and they can't sign in until enabled.`)) return;
  run(() => call(api.POST("/enterprises/{enterprise}/local-accounts/{login}/disable", account(a.login))), () => `${a.login} is disabled.`);
};
const enable = (a: Account) =>
  run(() => call(api.POST("/enterprises/{enterprise}/local-accounts/{login}/enable", account(a.login))), () => `${a.login} may sign in again.`);
const remove = (a: Account) => {
  if (!confirm(`Delete ${a.login}? Their passkeys and password go, they are signed out everywhere, and their account can't be reset or enabled again.`)) return;
  run(() => call(api.DELETE("/enterprises/{enterprise}/local-accounts/{login}", account(a.login))), () => `${a.login} was deleted.`);
};
const revoke = (id: string, login: string) =>
  run(
    () => call(api.DELETE("/enterprises/{enterprise}/local-invitations/{invitation_id}", { params: { path: { enterprise: slug.value, invitation_id: id } } })),
    () => `${login}'s invitation was revoked.`,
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

    <section class="box" aria-labelledby="la-people-h">
      <header class="box-header"><h3 id="la-people-h" class="h">People</h3></header>
      <ErrorState v-if="people.error" :error="people.error" />
      <Loading v-else-if="!people.data" />
      <template v-else>
        <p v-if="!people.data.accounts.length" class="box-row secondary">Nobody has a local account yet.</p>
        <table v-else class="table">
          <thead>
            <tr>
              <th scope="col">Account</th>
              <th scope="col">Status</th>
              <th scope="col">Last signed in</th>
              <th scope="col">Signs in with</th>
              <th v-if="can('enterprise.idps.write')" scope="col"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="a in people.data.accounts" :key="a.login">
              <th scope="row">
                {{ a.login }}<span v-if="a.name" class="secondary"> · {{ a.name }}</span>
                <span v-if="a.owner" class="small secondary"> (owner)</span>
              </th>
              <td>
                <span v-if="a.status === 'disabled'" class="text-danger">Disabled <RelTime v-if="a.disabled_at" :at="a.disabled_at" /></span>
                <span v-else-if="a.inactive" class="text-attention">Unused for {{ people.data.inactive_days }} days</span>
                <span v-else>Active</span>
              </td>
              <td><RelTime v-if="a.last_sign_in_at" :at="a.last_sign_in_at" /><span v-else class="secondary">Never</span></td>
              <td class="small">
                {{ a.passkeys }} passkey{{ a.passkeys === 1 ? "" : "s" }}<template v-if="a.credentials.includes('password')">
                  · password{{ a.credentials.includes("totp") ? " and app" : "" }}</template
                >
              </td>
              <td v-if="can('enterprise.idps.write')" class="actions">
                <button v-if="a.status === 'disabled'" type="button" class="btn btn-small" :disabled="busy" @click="enable(a)">Enable</button>
                <button v-else type="button" class="btn btn-small" :disabled="busy" @click="disable(a)">Disable</button>
                <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(a)">Delete</button>
              </td>
            </tr>
          </tbody>
        </table>
        <p class="box-row small secondary">
          Owners are told of an account nobody has used for {{ people.data.inactive_days }} days. A disabled account keeps its data and
          seat; a deleted one is gone, as a person deactivated at an identity provider is.
        </p>
      </template>
    </section>

    <section v-if="people.data?.invitations.length" class="box" aria-labelledby="la-open-h">
      <header class="box-header"><h3 id="la-open-h" class="h">Open invitations</h3></header>
      <table class="table">
        <tbody>
          <tr v-for="i in people.data.invitations" :key="i.id">
            <th scope="row">
              {{ i.login }}<span v-if="i.reset" class="small secondary"> (reset)</span><span v-if="i.owner" class="small secondary"> (owner)</span>
            </th>
            <td class="small">
              <span v-if="i.expired" class="text-danger">Expired <RelTime :at="i.expires_at" /></span>
              <span v-else>Expires <RelTime :at="i.expires_at" /></span>
            </td>
            <td class="small secondary">by {{ i.created_by }}<template v-if="i.email"> · {{ i.email }}</template></td>
            <td v-if="can('enterprise.idps.write')" class="actions">
              <button type="button" class="btn btn-small" :disabled="busy" @click="revoke(i.id, i.login)">Revoke</button>
            </td>
          </tr>
        </tbody>
      </table>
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

.actions {
  display: flex;
  gap: var(--space-2);
  justify-content: flex-end;
}

fieldset {
  margin: 0;
  padding: 0;
  border: 0;
}
</style>
