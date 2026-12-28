<script setup lang="ts">
// The passkey dialog (docs/design/passkey-admin-approval.md §2): a write
// was refused 403 passkey_required. Confirm runs navigator.credentials.get
// on the check's options and answers it; a two-person check then waits
// here for a second admin. The middleware (lib/reauth.ts) repeats the
// request once the check may be used.
import { computed, nextTick, onBeforeUnmount, ref, watch } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import { failure } from "@/lib/mutate";
import { credentialJSON, describeOperation, passkeysSupported, requestOptions } from "@/lib/passkeys";
import { closePasskey, prompt } from "@/lib/reauth";
import { ApiError } from "@/lib/load";

const dialog = ref<HTMLDialogElement>();
const busy = ref(false);
const error = ref("");
/** Waiting on a second admin. */
const waiting = ref(false);
let timer: ReturnType<typeof setTimeout> | undefined;

const ch = computed(() => prompt.challenge);
const what = computed(() => (ch.value ? describeOperation(ch.value.operation) : ""));

watch(
  () => prompt.open,
  async (open) => {
    error.value = "";
    waiting.value = false;
    busy.value = false;
    await nextTick();
    if (open && !dialog.value?.open) dialog.value?.showModal();
    if (!open && dialog.value?.open) dialog.value.close();
  },
);

function stop() {
  if (timer) clearTimeout(timer);
  timer = undefined;
}
onBeforeUnmount(stop);

function cancel() {
  stop();
  closePasskey(null);
}

async function poll(id: string) {
  const r = await api.GET("/user/passkey-checks/{check_id}", { params: { path: { check_id: id } } });
  if (!prompt.open) return;
  const state = r.data?.state;
  if (state === "approved") {
    stop();
    closePasskey(id);
    return;
  }
  if (state === "rejected" || state === "expired" || state === "used" || !r.data) {
    waiting.value = false;
    error.value =
      state === "rejected"
        ? `${r.data?.decided_by || "Another admin"} rejected it${r.data?.reason ? `: ${r.data.reason}` : "."}`
        : "The request expired before another admin approved it.";
    return;
  }
  timer = setTimeout(() => void poll(id), 3000);
}

async function confirm() {
  const c = ch.value;
  if (!c?.check_id || !c.options) return;
  busy.value = true;
  error.value = "";
  try {
    const cred = (await navigator.credentials.get({ publicKey: requestOptions(c.options) })) as PublicKeyCredential | null;
    if (!cred) throw new Error("no passkey");
    const r = await api.POST("/user/passkey-checks/{check_id}", {
      params: { path: { check_id: c.check_id } },
      body: { credential: credentialJSON(cred) },
    });
    if (!r.data) throw new ApiError(r.response.status, r.error);
    if (r.data.state === "pending") {
      waiting.value = true;
      timer = setTimeout(() => void poll(c.check_id!), 3000);
      return;
    }
    closePasskey(c.check_id);
  } catch (e) {
    error.value =
      e instanceof DOMException
        ? e.name === "NotAllowedError"
          ? "The passkey wasn't used: it was cancelled, or timed out. Try again."
          : `Your browser couldn't use a passkey: ${e.message}`
        : failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <dialog ref="dialog" class="passkey" aria-labelledby="pk-title" @cancel.prevent="cancel">
    <template v-if="ch">
      <h2 id="pk-title" class="title"><Icon name="passkey-fill" /> Confirm with your passkey</h2>
      <p class="secondary">{{ prompt.detail }}</p>
      <p class="small">
        <span class="muted">Action:</span> <strong>{{ what }}</strong>
      </p>
      <template v-if="ch.enrol">
        <p>Add a passkey in your settings, then try again.</p>
        <div class="actions">
          <RouterLink class="btn btn-primary" :to="ch.enrol" @click="cancel">Add a passkey</RouterLink>
          <button type="button" class="btn" @click="cancel">Cancel</button>
        </div>
      </template>
      <template v-else-if="ch.check_id">
        <p v-if="!passkeysSupported()" class="text-danger" role="alert">This browser can't use passkeys.</p>
        <p v-if="ch.two_person && !waiting" class="small secondary">Another admin must approve it with their passkey too, within the hour.</p>
        <p v-if="waiting" class="small" role="status"><Icon name="clock" /> Waiting for another admin to approve it. You can leave this open.</p>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
        <div class="actions">
          <button v-if="!waiting" type="button" class="btn btn-primary" :disabled="busy || !passkeysSupported()" @click="confirm">
            {{ busy ? "Waiting for your passkey…" : "Use my passkey" }}
          </button>
          <a v-if="prompt.signIn && !waiting" class="btn" :href="prompt.signIn">Sign in again instead</a>
          <button type="button" class="btn" @click="cancel">Cancel</button>
        </div>
      </template>
      <template v-else>
        <p>Do this in the browser, signed in.</p>
        <div class="actions"><button type="button" class="btn" @click="cancel">Close</button></div>
      </template>
    </template>
  </dialog>
</template>

<style scoped>
.passkey {
  max-width: 28rem;
  padding: 20px;
  border: 1px solid var(--color-border-default);
  border-radius: 8px;
  background: var(--color-surface-page);
  color: inherit;
}

.passkey::backdrop {
  background: rgb(0 0 0 / 40%);
}

.title {
  display: flex;
  gap: 8px;
  align-items: center;
  margin: 0 0 8px;
  font-size: var(--font-size-h3);
}

.actions {
  display: flex;
  gap: 8px;
  margin-top: 16px;
}
</style>
