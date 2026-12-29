<script setup lang="ts">
// Your settings › Passkeys (docs/design/passkey-admin-approval.md): the
// passkeys you registered in Hagane, a second factor beside your identity
// provider's sign-in that sensitive admin actions ask for; and other
// admins' requests waiting on your approval. A local account's password
// and authenticator app are here too (LocalSignInSettings).
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LocalSignInSettings from "@/components/LocalSignInSettings.vue";
import RelTime from "@/components/RelTime.vue";
import { ApiError, call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { creationOptions, credentialJSON, describeOperation, passkeysSupported } from "@/lib/passkeys";
import { session } from "@/lib/session";

const round = ref(0);
const list = useLoad(() => `${session.user?.login}#passkeys#${round.value}`, () => call(api.GET("/user/passkeys")));
const approvals = useLoad(() => `${session.user?.login}#passkey-approvals#${round.value}`, () => call(api.GET("/user/passkey-approvals")));
const busy = ref(false);
const error = ref("");
const name = ref("");
const renaming = ref("");
const newName = ref("");
const removing = ref("");
const rejecting = ref("");
const reason = ref("");
const supported = passkeysSupported();
const enrolBy = computed(() => list.data?.enrol_by);

async function run(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    renaming.value = removing.value = rejecting.value = reason.value = "";
    round.value++;
  } catch (e) {
    error.value =
      e instanceof DOMException
        ? e.name === "NotAllowedError"
          ? "The passkey wasn't made: it was cancelled, or timed out."
          : e.name === "InvalidStateError"
            ? "That authenticator has a passkey here already."
            : `Your browser couldn't make a passkey: ${e.message}`
        : failure(e);
  } finally {
    busy.value = false;
  }
}

const add = () =>
  run(async () => {
    const reg = await call(api.POST("/user/passkey-registrations"));
    const cred = (await navigator.credentials.create({ publicKey: creationOptions(reg.options) })) as PublicKeyCredential | null;
    if (!cred) throw new Error("no passkey");
    const r = await api.POST("/user/passkeys", { body: { registration_id: reg.id, credential: credentialJSON(cred), ...(name.value.trim() ? { name: name.value.trim() } : {}) } });
    if (!r.data) throw new ApiError(r.response.status, r.error);
    name.value = "";
  });
const rename = (id: string) =>
  run(() => call(api.PATCH("/user/passkeys/{passkey_id}", { params: { path: { passkey_id: id } }, body: { name: newName.value.trim() } })));
const remove = (id: string) => run(() => done(api.DELETE("/user/passkeys/{passkey_id}", { params: { path: { passkey_id: id } } })));
const approve = (id: string) => run(() => done(api.POST("/user/passkey-approvals/{check_id}/approve", { params: { path: { check_id: id } }, body: {} })));
const reject = (id: string) =>
  run(() => done(api.POST("/user/passkey-approvals/{check_id}/reject", { params: { path: { check_id: id } }, body: { reason: reason.value.trim() } })));
</script>

<template>
  <div class="stack">
    <h2 class="title">Passkeys</h2>
    <p class="secondary intro">
      A passkey is a second factor, beside your sign-in, that Hagane asks for before sensitive admin actions: changing who may sign in, what is
      recorded, or what can be lost. Keep two, on different devices, so losing one doesn't lock you out of them.
    </p>
    <p v-if="enrolBy" class="flash flash-warn" role="status">
      Your enterprise requires a passkey of admins. Add one before <RelTime :at="enrolBy" />, or those actions will wait until you do.
    </p>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

    <section class="box" aria-labelledby="pk-h">
      <header class="box-header"><h3 id="pk-h" class="h">Your passkeys</h3></header>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="!list.data" />
      <template v-else>
        <p v-if="!list.data.items.length" class="box-row secondary">You have no passkeys.</p>
        <ul v-else class="list">
          <li v-for="k in list.data.items" :key="k.id" class="box-row row">
            <Icon name="passkey-fill" class="muted" />
            <div class="grow">
              <p v-if="renaming !== k.id">
                <strong>{{ k.name }}</strong> <span v-if="k.synced" class="tag tag-outline">Synced</span>
              </p>
              <form v-else class="field-row" @submit.prevent="rename(k.id)">
                <label class="sr-only" :for="`pk-name-${k.id}`">Name</label>
                <input :id="`pk-name-${k.id}`" v-model="newName" class="input" maxlength="64" required />
                <button type="submit" class="btn btn-small" :disabled="busy">Save</button>
                <button type="button" class="btn btn-small" @click="renaming = ''">Cancel</button>
              </form>
              <p class="small secondary">
                Added <RelTime :at="k.created_at" /> ·
                <template v-if="k.last_used_at">Last used <RelTime :at="k.last_used_at" /></template>
                <template v-else>Never used</template>
              </p>
            </div>
            <template v-if="removing !== k.id">
              <button type="button" class="btn btn-small" :aria-label="`Rename ${k.name}`" @click="(renaming = k.id), (newName = k.name)">Rename</button>
              <button type="button" class="btn btn-small" :aria-label="`Remove ${k.name}`" @click="removing = k.id">Remove</button>
            </template>
            <span v-else class="field-row">
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(k.id)">Remove it</button>
              <button type="button" class="btn btn-small" @click="removing = ''">Cancel</button>
            </span>
          </li>
        </ul>
        <form class="box-row field-row" @submit.prevent="add">
          <label class="sr-only" for="pk-new">Name</label>
          <input id="pk-new" v-model="name" class="input" maxlength="64" placeholder="Name it, such as Laptop" />
          <button type="submit" class="btn btn-primary" :disabled="busy || !supported">Add a passkey</button>
          <span v-if="!supported" class="small text-danger">This browser can't make passkeys.</span>
        </form>
      </template>
    </section>

    <LocalSignInSettings @changed="round++" />

    <section id="approvals" class="box" aria-labelledby="pa-h">
      <header class="box-header"><h3 id="pa-h" class="h">Waiting on your approval</h3></header>
      <ErrorState v-if="approvals.error" :error="approvals.error" />
      <Loading v-else-if="!approvals.data" />
      <p v-else-if="!approvals.data.items.length" class="box-row secondary">
        Nothing. When your enterprise's two-person rule is on, other admins' riskiest requests wait here for another admin's passkey.
      </p>
      <ul v-else class="list">
        <li v-for="a in approvals.data.items" :key="a.id" class="box-row">
          <p>
            <strong>{{ a.requester }}</strong> asks to <strong>{{ describeOperation(a.operation).toLowerCase() }}</strong>
            <span class="small secondary"> · <RelTime :at="a.requested_at" />, expires <RelTime :at="a.expires_at" /></span>
          </p>
          <p class="small mono">{{ a.method }} {{ a.path }}</p>
          <pre v-if="Object.keys(a.body).length" class="small body">{{ JSON.stringify(a.body, null, 2) }}</pre>
          <div v-if="rejecting !== a.id" class="field-row">
            <button type="button" class="btn btn-small btn-primary" :disabled="busy" @click="approve(a.id)">Approve with my passkey</button>
            <button type="button" class="btn btn-small" @click="rejecting = a.id">Reject</button>
          </div>
          <form v-else class="field-row" @submit.prevent="reject(a.id)">
            <label class="sr-only" :for="`pa-why-${a.id}`">Why</label>
            <input :id="`pa-why-${a.id}`" v-model="reason" class="input" maxlength="1000" placeholder="Why, for them" />
            <button type="submit" class="btn btn-small btn-danger" :disabled="busy">Reject it</button>
            <button type="button" class="btn btn-small" @click="rejecting = ''">Cancel</button>
          </form>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.row {
  display: flex;
  gap: 12px;
  align-items: center;
}

.grow {
  flex: 1;
}

.grow p {
  margin: 0;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.body {
  max-height: 12rem;
  overflow: auto;
}
</style>
