<script setup lang="ts">
// Your SSH keys: what you clone and push with over SSH, as you. "Also use
// it to sign commits" adds the same key as a signing key too, as git's
// gpg.format=ssh uses it.
import { ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { session } from "@/lib/session";

const emit = defineEmits<{ signing: [] }>();
const round = ref(0);
const keys = useLoad(() => `${session.user?.login}#ssh#${round.value}`, () => call(api.GET("/user/ssh-keys")));
const adding = ref(false);
const title = ref("");
const key = ref("");
const signs = ref(false);
const busy = ref(false);
const error = ref("");
const removing = ref("");
const looksPrivate = (k: string) => k.includes("PRIVATE KEY");
async function add() {
  busy.value = true;
  error.value = "";
  const body = { key: key.value.trim(), ...(title.value.trim() ? { title: title.value.trim() } : {}) };
  try {
    await call(api.POST("/user/ssh-keys", { body }));
    round.value++;
    if (signs.value) {
      try {
        await call(api.POST("/user/signing-keys", { body }));
        emit("signing");
      } catch (e) {
        error.value = `Added for SSH, but not as a signing key: ${failure(e)}`;
      }
    }
    title.value = "";
    key.value = "";
    signs.value = false;
    adding.value = false;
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
    await done(api.DELETE("/user/ssh-keys/{key_id}", { params: { path: { key_id: id } } }));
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
  <section class="box" aria-labelledby="ssh-h">
    <header class="box-header head">
      <h2 id="ssh-h" class="h">SSH keys</h2>
      <button v-if="!adding" type="button" class="btn btn-small btn-primary" @click="adding = true">Add an SSH key</button>
    </header>
    <form v-if="adding" class="pad stack-sm note" aria-label="Add an SSH key" @submit.prevent="add">
      <div class="field">
        <label for="ssh-title">Title <span class="muted">(optional)</span></label>
        <input id="ssh-title" v-model="title" class="input" maxlength="255" placeholder="The key's comment, if it has one" />
      </div>
      <div class="field">
        <label for="ssh-key">Public key</label>
        <textarea id="ssh-key" v-model="key" class="input mono" rows="3" required spellcheck="false" autocomplete="off" placeholder="ssh-ed25519 AAAA… you@laptop" />
        <p v-if="looksPrivate(key)" class="help small text-danger">That's a private key. Paste the .pub file's line instead, and keep this one to yourself.</p>
        <p v-else class="help small secondary">One line of your .pub file: Ed25519, ECDSA or RSA of 2048 bits or more.</p>
      </div>
      <label class="small check"><input v-model="signs" type="checkbox" /> Also use it to sign commits</label>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !key.trim() || looksPrivate(key)">Add key</button>
        <button type="button" class="btn" @click="adding = false">Cancel</button>
      </div>
    </form>
    <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
    <ErrorState v-if="keys.error" :error="keys.error" />
    <Loading v-else-if="!keys.data" />
    <p v-else-if="!keys.data.items.length" class="box-empty">No SSH keys yet. Add one to clone and push over SSH.</p>
    <ul v-else class="list">
      <li v-for="k in keys.data.items" :key="k.id" class="box-row row">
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

<style scoped>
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

.check {
  display: flex;
  align-items: center;
  gap: var(--space-2);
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
