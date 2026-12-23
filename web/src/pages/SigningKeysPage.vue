<script setup lang="ts">
// Your SSH and GPG keys: the SSH keys you clone and push with, and the
// signing keys, SSH and OpenPGP, your commits' signatures verify with. A
// commit shows as Verified when it's signed with one of them and its
// committer's email is one of yours.
import { ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import SSHKeysPanel from "@/components/SSHKeysPanel.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { session } from "@/lib/session";

const round = ref(0);
const keys = useLoad(() => `${session.user?.login}#${round.value}`, () => call(api.GET("/user/signing-keys")));
const adding = ref(false);
const title = ref("");
const key = ref("");
const busy = ref(false);
const error = ref("");
const removing = ref("");
const guess = (k: string) => (k.trim().startsWith("-----BEGIN PGP") ? "An OpenPGP key" : /^(ssh-|ecdsa-|sk-)/.test(k.trim()) ? "An SSH key" : "");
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
    <p class="secondary intro">SSH keys clone and push over SSH as you. Signing keys make the commits you sign show as <strong>Verified</strong>.</p>
    <SSHKeysPanel @signing="round++" />
    <section class="box" aria-labelledby="sk-h">
      <header class="box-header head">
        <h2 id="sk-h" class="h">Signing keys</h2>
        <button v-if="!adding" type="button" class="btn btn-small btn-primary" @click="adding = true">Add a signing key</button>
      </header>
      <form v-if="adding" class="pad stack-sm note" aria-label="Add a signing key" @submit.prevent="add">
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
            rows="6"
            required
            spellcheck="false"
            autocomplete="off"
            placeholder="ssh-ed25519 AAAA… or -----BEGIN PGP PUBLIC KEY BLOCK-----"
          />
          <p class="help small secondary">{{ guess(key) || "An SSH public key, or an armored OpenPGP public key. Never the private key." }}</p>
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="busy || !key.trim()">Add key</button>
          <button type="button" class="btn" @click="adding = false">Cancel</button>
        </div>
      </form>
      <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
      <ErrorState v-if="keys.error" :error="keys.error" />
      <Loading v-else-if="!keys.data" />
      <p v-else-if="!keys.data.items.length" class="box-empty">No signing keys yet.</p>
      <ul v-else class="list">
        <li v-for="k in keys.data.items" :key="k.id" class="box-row row key">
          <Icon name="key" class="muted" />
          <div class="grow">
            <p>
              <strong>{{ k.title || (k.kind === "gpg" ? "OpenPGP key" : "SSH key") }}</strong>
              <span class="tag tag-outline">{{ k.kind === "gpg" ? "OpenPGP" : "SSH" }}</span>
            </p>
            <p class="small mono secondary fp">{{ k.fingerprint }}</p>
            <p class="small secondary">
              Added <RelTime :at="k.created_at" /><template v-if="k.emails.length"> · the key names {{ k.emails.join(", ") }}</template>
            </p>
          </div>
          <button v-if="removing !== k.id" type="button" class="btn btn-small" :aria-label="`Delete ${k.title || k.fingerprint}`" @click="removing = k.id">Delete</button>
          <span v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(k.id)">Delete key</button>
            <button type="button" class="btn btn-small" @click="removing = ''">Cancel</button>
          </span>
        </li>
      </ul>
    </section>
    <p class="small secondary">
      A signed commit verifies when its committer's email is one of yours. Hagane only checks signatures: sign with git
      (<span class="mono">git config commit.gpgsign true</span>). Deleting a signing key turns the commits it signed Unverified.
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
