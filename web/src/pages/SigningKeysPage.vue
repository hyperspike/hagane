<script setup lang="ts">
// Your SSH and GPG keys: the SSH keys you clone and push with, the GPG
// keys and SSH signing keys your commits' signatures verify with, and the
// emails they verify by. A commit shows as Verified when it's signed with
// one of your keys and its committer's email is one of yours.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import GPGKeysPanel from "@/components/GPGKeysPanel.vue";
import Icon from "@/components/Icon.vue";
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
async function add() {
  busy.value = true;
  error.value = "";
  try {
    await call(api.POST("/user/signing-keys", { body: { key: key.value.trim(), ...(title.value.trim() ? { title: title.value.trim() } : {}) } }));
    title.value = "";
    key.value = "";
    adding.value = false;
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
  <div class="container page narrow stack">
    <h1 class="h1">SSH and GPG keys</h1>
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
    <SSHKeysPanel @signing="round++" />
    <ErrorState v-if="keys.error" :error="keys.error" />
    <Loading v-else-if="!keys.data" />
    <template v-else>
      <GPGKeysPanel :keys="gpgKeys" :emails="keys.data.commit_emails" @changed="round++" />
      <section class="box" aria-labelledby="sk-h">
        <header class="box-header head">
          <h2 id="sk-h" class="h">SSH signing keys</h2>
          <button v-if="!adding" type="button" class="btn btn-small btn-primary" @click="adding = true">Add an SSH signing key</button>
        </header>
        <form v-if="adding" class="pad stack-sm note" aria-label="Add an SSH signing key" @submit.prevent="add">
          <div class="field">
            <label for="sk-title">Title <span class="muted">(optional)</span></label>
            <input id="sk-title" v-model="title" class="input" maxlength="255" placeholder="Work laptop" />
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
              :aria-invalid="refusal ? 'true' : undefined"
              aria-describedby="sk-key-help"
            />
            <p id="sk-key-help" class="help small" :class="refusal ? 'text-danger' : 'secondary'">
              {{ refusal || "An SSH public key, as git's user.signingkey names it with gpg.format ssh. Never the private key." }}
            </p>
          </div>
          <div class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="busy || !key.trim() || !!refusal">Add key</button>
            <button type="button" class="btn" @click="adding = false">Cancel</button>
          </div>
        </form>
        <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
        <p v-if="!sshKeys.length" class="box-empty">No SSH signing keys yet.</p>
        <ul v-else class="list">
          <li v-for="k in sshKeys" :key="k.id" class="box-row row key">
            <Icon name="key" class="muted" />
            <div class="grow">
              <p><strong>{{ k.title || "SSH key" }}</strong></p>
              <p class="small mono secondary fp">{{ k.fingerprint }}</p>
              <p class="small secondary">Added <RelTime :at="k.created_at" /></p>
            </div>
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
      Hagane only checks signatures: sign with git (<span class="mono">git config commit.gpgsign true</span>, and
      <span class="mono">gpg.format ssh</span> for an SSH key). A key is checked as it is now, so deleting, revoking or letting a key expire
      turns the commits it signed Unverified.
    </p>
  </div>
</template>

<style scoped>
.narrow {
  max-width: 880px;
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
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
</style>
