<script setup lang="ts">
// Your SSH and GPG keys: the SSH keys you clone and push with, the GPG
// keys and SSH signing keys your commits' signatures verify with, and the
// emails they verify by. A commit shows as Verified when it's signed with
// one of your keys and its committer's email is one of yours. Adding a
// signing key, or confirming one added before Hagane asked for proof,
// takes its signature over a challenge (KeyProof).
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GPGKeysPanel from "@/components/GPGKeysPanel.vue";
import Icon from "@/components/Icon.vue";
import KeyProof from "@/components/KeyProof.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import SSHKeysPanel from "@/components/SSHKeysPanel.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { keyKind } from "@/lib/gpg";
import { session } from "@/lib/session";

const round = ref(0);
const keys = useLoad(() => `${session.user?.login}#${round.value}`, () => call(api.GET("/user/signing-keys")));
const adding = ref(false);
const title = ref("");
const key = ref("");
const busy = ref(false);
const error = ref("");
const removing = ref("");
const proving = ref(false);
const confirming = ref("");
const unconfirmed = computed(() => keys.data?.items.filter((k) => !k.confirmed_at).length ?? 0);
const gpgKeys = computed(() => keys.data?.items.filter((k) => k.kind === "gpg") ?? []);
const sshKeys = computed(() => keys.data?.items.filter((k) => k.kind === "ssh") ?? []);
const refusal = computed(() => {
  const k = keyKind(key.value);
  return k === "gpg" || k === "gpg-private"
    ? "That's a GPG key: add it under GPG keys."
    : k === "ssh-private"
      ? "That's a private key. Give the public one, from the .pub file."
      : "";
});
function cancel() {
  adding.value = false;
  proving.value = false;
}
// The SSH keys panel's "also use it to sign commits": the same key, at its
// proof.
function signWith(k: string, t: string) {
  key.value = k;
  title.value = t;
  adding.value = true;
  proving.value = true;
}
async function add(challenge: string, signature: string) {
  busy.value = true;
  error.value = "";
  try {
    await call(
      api.POST("/user/signing-keys", {
        body: { key: key.value.trim(), challenge, signature, ...(title.value.trim() ? { title: title.value.trim() } : {}) },
      }),
    );
    title.value = "";
    key.value = "";
    cancel();
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function confirm(id: string, challenge: string, signature: string) {
  busy.value = true;
  error.value = "";
  try {
    await call(api.POST("/user/signing-keys/{key_id}/confirm", { params: { path: { key_id: id } }, body: { challenge, signature } }));
    confirming.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function remove(id: string) {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/user/signing-keys/{key_id}", { params: { path: { key_id: id } } }));
    removing.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <h2 class="title">SSH and GPG keys</h2>
    <p class="secondary intro">
      SSH keys clone and push over SSH as you. GPG keys and SSH signing keys make the commits you sign show as <strong>Verified</strong>.
    </p>
    <p v-if="keys.data && keys.data.commit_emails.length" class="small secondary intro">
      A signed commit verifies when its committer email is one of yours:
      <template v-for="(e, i) in keys.data.commit_emails" :key="e"><span v-if="i">, </span><strong class="mono">{{ e }}</strong></template>.
    </p>
    <p v-else-if="keys.data" class="small text-attention intro" role="note">
      <Icon name="alert" :size="12" /> Your identity provider hasn't given Hagane an email of yours, so no commit you sign verifies yet.
    </p>
    <p v-if="unconfirmed" class="small text-attention intro" role="note">
      <Icon name="alert" :size="12" />
      {{ unconfirmed === 1 ? "One of your signing keys was" : `${unconfirmed} of your signing keys were` }} added before Hagane asked you to show a
      key is yours. Until you confirm {{ unconfirmed === 1 ? "it" : "them" }}, the commits {{ unconfirmed === 1 ? "it signs" : "they sign" }} show
      as Unverified, and pushes that must be signed are refused.
    </p>
    <SSHKeysPanel @sign="signWith" />
    <ErrorState v-if="keys.error" :error="keys.error" />
    <Loading v-else-if="!keys.data" />
    <template v-else>
      <GPGKeysPanel :keys="gpgKeys" :emails="keys.data.commit_emails" @changed="round++" />
      <section class="box" aria-labelledby="sk-h">
        <header class="box-header head">
          <h2 id="sk-h" class="h">SSH signing keys</h2>
          <button v-if="!adding" type="button" class="btn btn-small btn-primary" @click="adding = true">Add an SSH signing key</button>
        </header>
        <form v-if="adding" class="pad stack-sm note" aria-label="Add an SSH signing key" @submit.prevent="proving = true">
          <div class="field">
            <label for="sk-title">Title <span class="muted">(optional)</span></label>
            <input id="sk-title" v-model="title" class="input" maxlength="255" placeholder="Work laptop" :readonly="proving" />
          </div>
          <div class="field">
            <label for="sk-key">Public key</label>
            <textarea
              id="sk-key"
              v-model="key"
              class="input mono"
              rows="3"
              required
              spellcheck="false"
              autocomplete="off"
              placeholder="ssh-ed25519 AAAA…"
              :readonly="proving"
              :aria-invalid="refusal ? 'true' : undefined"
              aria-describedby="sk-key-help"
            />
            <p id="sk-key-help" class="help small" :class="refusal ? 'text-danger' : 'secondary'">
              {{ refusal || "An SSH public key, as git's user.signingkey names it with gpg.format ssh. Never the private key." }}
            </p>
          </div>
          <KeyProof v-if="proving" kind="ssh" :busy="busy" action="Add key" id-prefix="sk" @proof="add" @cancel="cancel" />
          <div v-else class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="busy || !key.trim() || !!refusal">Next</button>
            <button type="button" class="btn" @click="cancel">Cancel</button>
          </div>
        </form>
        <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
        <p v-if="!sshKeys.length" class="box-empty">No SSH signing keys yet.</p>
        <ul v-else class="list">
          <li v-for="k in sshKeys" :key="k.id" class="box-row row key">
            <Icon name="key" class="muted" />
            <div class="grow stack-sm">
              <p class="titles">
                <strong>{{ k.title || "SSH key" }}</strong>
                <span v-if="!k.confirmed_at" class="tag tag-outline text-attention">Unconfirmed</span>
              </p>
              <p class="small mono secondary fp">{{ k.fingerprint }}</p>
              <p class="small secondary">Added <RelTime :at="k.created_at" /></p>
              <KeyProof
                v-if="confirming === k.id"
                kind="ssh"
                :busy="busy"
                action="Confirm key"
                :id-prefix="`sk-${k.id}`"
                @proof="(c, s) => confirm(k.id, c, s)"
                @cancel="confirming = ''"
              />
            </div>
            <button v-if="!k.confirmed_at && confirming !== k.id" type="button" class="btn btn-small" :aria-label="`Confirm ${k.title || k.fingerprint}`" @click="confirming = k.id">
              Confirm
            </button>
            <button v-if="removing !== k.id" type="button" class="btn btn-small" :aria-label="`Delete ${k.title || k.fingerprint}`" @click="removing = k.id">Delete</button>
            <span v-else class="field-row">
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(k.id)">Delete key</button>
              <button type="button" class="btn btn-small" @click="removing = ''">Cancel</button>
            </span>
          </li>
        </ul>
      </section>
    </template>
    <p class="small secondary">
      Hagane only checks signatures, and holds no private key: the challenge shows you hold one. Sign with git (<span class="mono">git config commit.gpgsign true</span>, and
      <span class="mono">gpg.format ssh</span> for an SSH key). A key is checked as it is now, so deleting, revoking or letting a key expire
      turns the commits it signed Unverified.
    </p>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro,
.stack > p {
  margin: 0;
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.err {
  margin: 0;
}

.note {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
  align-items: flex-start;
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.fp {
  word-break: break-all;
}

.titles {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

/* A key's title is often an address or a host name: one long word, which
   on a phone wraps rather than widening the page, and its tags go under it. */
.titles strong {
  min-width: 0;
  overflow-wrap: anywhere;
}

.tag.text-attention {
  color: var(--color-attention-text);
  border-color: currentColor;
}
</style>
