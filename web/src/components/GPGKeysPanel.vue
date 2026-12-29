<script setup lang="ts">
// Your GPG keys: the OpenPGP keys your commits' signatures verify with.
// Each shows what gpg and git call it (its long key id and fingerprint),
// when it expires, its subkeys, and which of its emails a commit can
// verify by: a commit verifies by your own emails, not the key's. Adding
// a key, or confirming one added before Hagane asked for proof, takes its
// signature over a challenge (KeyProof).
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { SigningKey } from "@/api/types";
import Icon from "@/components/Icon.vue";
import KeyProof from "@/components/KeyProof.vue";
import RelTime from "@/components/RelTime.vue";
import { absoluteTime } from "@/lib/format";
import { groupFingerprint, keyEmails, keyKind, stateHelp, stateTag } from "@/lib/gpg";
import { call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

const props = defineProps<{ keys: SigningKey[]; emails: string[] }>();
const emit = defineEmits<{ changed: [] }>();
const adding = ref(false);
const title = ref("");
const key = ref("");
const busy = ref(false);
const error = ref("");
const removing = ref("");
const open = ref("");
const proving = ref(false);
const confirming = ref("");
function cancel() {
  adding.value = false;
  proving.value = false;
}
const kind = computed(() => keyKind(key.value));
const refusal = computed(
  () =>
    ({
      "gpg-private": "That's a private key. Export the public one: gpg --armor --export <key id>.",
      "ssh-private": "That's an SSH private key. A GPG key starts with -----BEGIN PGP PUBLIC KEY BLOCK-----.",
      ssh: "That's an SSH key: add it under SSH keys, or SSH signing keys to sign with it.",
    })[kind.value as string] ?? "",
);
const expiry = (k: { expires_at?: string; state: string }) =>
  !k.expires_at ? "Never expires" : `${k.state === "expired" ? "Expired" : "Expires"} ${absoluteTime(k.expires_at)}`;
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
    emit("changed");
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
    emit("changed");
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
    emit("changed");
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const shown = computed(() => props.keys.map((k) => ({ k, emails: keyEmails(k, props.emails), help: stateHelp(k) })));
</script>

<template>
  <section class="box" aria-labelledby="gpg-h">
    <header class="box-header head">
      <h2 id="gpg-h" class="h">GPG keys</h2>
      <button v-if="!adding" type="button" class="btn btn-small btn-primary" @click="adding = true">Add a GPG key</button>
    </header>
    <form v-if="adding" class="pad stack-sm note" aria-label="Add a GPG key" @submit.prevent="proving = true">
      <div class="field">
        <label for="gpg-title">Title <span class="muted">(optional)</span></label>
        <input id="gpg-title" v-model="title" class="input" maxlength="255" placeholder="Work laptop" :readonly="proving" />
      </div>
      <div class="field">
        <label for="gpg-key">Public key</label>
        <textarea
          id="gpg-key"
          v-model="key"
          class="input mono"
          rows="8"
          required
          spellcheck="false"
          autocomplete="off"
          placeholder="-----BEGIN PGP PUBLIC KEY BLOCK-----"
          :readonly="proving"
          :aria-invalid="refusal ? 'true' : undefined"
          aria-describedby="gpg-key-help"
        />
        <p id="gpg-key-help" class="help small" :class="refusal ? 'text-danger' : 'secondary'">
          {{ refusal || "The armored public key, from gpg --armor --export <key id>. Never the private key." }}
        </p>
      </div>
      <KeyProof v-if="proving" kind="gpg" :busy="busy" action="Add key" id-prefix="gpg" @proof="add" @cancel="cancel" />
      <div v-else class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !key.trim() || !!refusal">Next</button>
        <button type="button" class="btn" @click="cancel">Cancel</button>
      </div>
    </form>
    <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
    <div v-if="!keys.length" class="box-empty empty">
      <p>No GPG keys yet.</p>
      <p class="small secondary">Find your key's id, export it, and tell git to sign with it:</p>
      <pre class="mono small cmds">gpg --list-secret-keys --keyid-format long
gpg --armor --export &lt;key id&gt;
git config --global user.signingkey &lt;key id&gt;
git config --global commit.gpgsign true</pre>
    </div>
    <ul v-else class="list">
      <li v-for="{ k, emails: es, help } in shown" :key="k.id" class="box-row row">
        <Icon name="key" class="muted" />
        <div class="grow stack-xs">
          <p class="titles">
            <strong>{{ k.title || k.emails[0] || "GPG key" }}</strong>
            <span v-if="!k.confirmed_at" class="tag tag-outline text-attention">Unconfirmed</span>
            <span v-if="stateTag[k.state]" class="tag tag-outline" :class="k.state === 'cannot_sign' ? 'text-attention' : 'text-danger'">{{ stateTag[k.state] }}</span>
          </p>
          <dl class="facts small">
            <dt>Key ID</dt>
            <dd class="mono">{{ k.key_id }}</dd>
            <dt>Fingerprint</dt>
            <dd class="mono fp">{{ groupFingerprint(k.fingerprint) }}</dd>
            <template v-if="es.length">
              <dt>Emails</dt>
              <dd>
                <ul class="emails">
                  <li v-for="e in es" :key="e.email">
                    <span>{{ e.email }}</span>
                    <span v-if="e.yours" class="text-success"><Icon name="check" :size="12" /> yours</span>
                    <span v-else class="secondary">not one of yours</span>
                  </li>
                </ul>
              </dd>
            </template>
          </dl>
          <p class="small secondary">
            Added <RelTime :at="k.created_at" /> · <span :class="{ 'text-danger': k.state === 'expired' }">{{ expiry(k) }}</span>
            <template v-if="k.subkeys?.length">
              ·
              <button type="button" class="link" :aria-expanded="open === k.id" @click="open = open === k.id ? '' : k.id">
                {{ k.subkeys.length }} {{ k.subkeys.length === 1 ? "subkey" : "subkeys" }}
              </button>
            </template>
          </p>
          <ul v-if="open === k.id && k.subkeys?.length" class="subkeys small" :aria-label="`Subkeys of ${k.key_id}`">
            <li v-for="s in k.subkeys" :key="s.key_id">
              <span class="mono">{{ s.key_id }}</span>
              <span :class="s.can_sign ? '' : 'secondary'">{{ s.can_sign ? "signs" : "doesn't sign" }}</span>
              <span :class="s.state === 'valid' ? 'secondary' : 'text-danger'">{{ s.state === "revoked" ? "revoked" : expiry(s) }}</span>
            </li>
          </ul>
          <p v-if="help" class="small help-state" :class="k.state === 'cannot_sign' ? 'text-attention' : 'text-danger'">{{ help }}</p>
          <KeyProof
            v-if="confirming === k.id"
            kind="gpg"
            :key-id="k.key_id"
            :busy="busy"
            action="Confirm key"
            :id-prefix="`gpg-${k.id}`"
            @proof="(c, s) => confirm(k.id, c, s)"
            @cancel="confirming = ''"
          />
        </div>
        <button v-if="!k.confirmed_at && confirming !== k.id" type="button" class="btn btn-small" :aria-label="`Confirm ${k.title || k.key_id}`" @click="confirming = k.id">
          Confirm
        </button>
        <button v-if="removing !== k.id" type="button" class="btn btn-small" :aria-label="`Delete ${k.title || k.key_id}`" @click="removing = k.id">Delete</button>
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

.stack-sm p,
.stack-xs p,
.empty p {
  margin: 0;
}

.stack-xs {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.empty {
  display: flex;
  flex-direction: column;
  align-items: center;
  gap: var(--space-2);
}

.cmds {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-default);
  text-align: left;
  white-space: pre;
  overflow-x: auto;
}

.list,
.emails,
.subkeys {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
  align-items: flex-start;
}

.grow {
  flex: 1;
  min-width: 0;
}

.tag.text-danger {
  color: var(--color-danger-text);
  border-color: currentColor;
}

.tag.text-attention {
  color: var(--color-attention-text);
  border-color: currentColor;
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

.facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: 2px var(--space-3);
  margin: 0;
}

.facts dt {
  color: var(--color-text-secondary);
}

.facts dd {
  margin: 0;
  min-width: 0;
}

.fp {
  word-break: break-all;
}

.emails li,
.subkeys li {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-2);
}

.subkeys {
  display: flex;
  flex-direction: column;
  gap: 2px;
  padding-left: var(--space-3);
  border-left: var(--border-width) solid var(--color-border-subtle);
}

.link {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}

.link:hover {
  text-decoration: underline;
}
</style>
