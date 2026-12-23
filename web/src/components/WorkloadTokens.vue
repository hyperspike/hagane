<script setup lang="ts">
// A bot's, an agent's or your own tokens: minting one (shown once),
// narrowed to scopes and repositories if wanted, and revoking them. Every
// one expires: a bot's within 30 days, an agent's within 7, yours within 366.
import { computed, reactive, ref } from "vue";
import type { CreateWorkloadToken, NewWorkloadToken, WorkloadToken } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { SCOPE_GROUPS } from "@/lib/scopes";

const props = defineProps<{
  kind: "bot" | "agent" | "user";
  scopeKey: string;
  list: () => Promise<{ items: WorkloadToken[] }>;
  mint: (body: CreateWorkloadToken) => Promise<NewWorkloadToken>;
  revoke: (id: string) => Promise<void>;
}>();

const H = 3600, D = 24 * H;
const lifetimes = computed(() =>
  props.kind === "user"
    ? [{ s: D, l: "1 day" }, { s: 7 * D, l: "7 days" }, { s: 30 * D, l: "30 days" }, { s: 90 * D, l: "90 days" }, { s: 365 * D, l: "1 year" }]
    : props.kind === "bot"
    ? [{ s: H, l: "1 hour" }, { s: 8 * H, l: "8 hours" }, { s: D, l: "1 day" }, { s: 7 * D, l: "7 days" }, { s: 30 * D, l: "30 days" }]
    : [{ s: H, l: "1 hour" }, { s: 8 * H, l: "8 hours" }, { s: D, l: "1 day" }, { s: 7 * D, l: "7 days" }],
);
const tokens = useLoad(() => props.scopeKey, props.list);
const live = computed(() => (tokens.data?.items ?? []).filter((t) => !t.revoked && Date.parse(t.expires_at) > Date.now()));
const past = computed(() => (tokens.data?.items ?? []).filter((t) => !live.value.includes(t)));

const who = computed(() => (props.kind === "user" ? "you" : `the ${props.kind}`));
const minting = ref(false);
const blank = () => ({ name: "", expires_in: { user: 30 * D, bot: D, agent: 8 * H }[props.kind], run: "", repositories: "", scopes: [] as string[] });
const form = reactive(blank());
const busy = ref(false);
const error = ref("");
const fresh = ref<NewWorkloadToken | null>(null);
const copied = ref(false);
async function mint() {
  busy.value = true;
  error.value = "";
  try {
    const repos = form.repositories.split(/[\s,]+/).filter(Boolean);
    fresh.value = await props.mint({
      expires_in: form.expires_in,
      ...(form.name.trim() ? { name: form.name.trim() } : {}),
      ...(form.run.trim() ? { run: form.run.trim() } : {}),
      ...(repos.length ? { repositories: repos } : {}),
      ...(form.scopes.length ? { scopes: form.scopes } : {}),
    });
    copied.value = false;
    minting.value = false;
    Object.assign(form, blank());
    tokens.data = await props.list();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function copy() {
  await navigator.clipboard.writeText(fresh.value!.token);
  copied.value = true;
}
const revoking = ref("");
async function revoke(id: string) {
  busy.value = true;
  error.value = "";
  try {
    await props.revoke(id);
    revoking.value = "";
    tokens.data = await props.list();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const narrowed = (t: WorkloadToken) =>
  [t.permissions ? `${t.permissions.length} permission${t.permissions.length === 1 ? "" : "s"}` : "", t.repositories ? t.repositories.join(", ") : ""].filter(Boolean).join(" · ") ||
  `Everything ${who.value} may do`;
</script>

<template>
  <section class="box" aria-labelledby="wt-h">
    <header class="box-header head">
      <h2 id="wt-h" class="h"><Icon name="key" />Tokens</h2>
      <button v-if="!minting" type="button" class="btn btn-small btn-primary" @click="minting = true">New token</button>
    </header>

    <div v-if="fresh" class="pad stack-sm note fresh" role="status" aria-labelledby="wt-new-h">
      <h3 id="wt-new-h" class="h3">Copy the token now</h3>
      <p class="small">It won't be shown again. It expires <RelTime :at="fresh.expires_at" />.</p>
      <div class="field-row">
        <label for="wt-token" class="sr-only">Token</label>
        <input id="wt-token" :value="fresh.token" class="input mono grow" readonly @focus="($event.target as HTMLInputElement).select()" />
        <button type="button" class="btn" @click="copy"><Icon name="copy" />{{ copied ? "Copied" : "Copy" }}</button>
      </div>
      <p><button type="button" class="btn btn-small" @click="fresh = null">I've saved it</button></p>
    </div>

    <form v-if="minting" class="pad stack-sm note" aria-label="New token" @submit.prevent="mint">
      <div class="two">
        <div class="field">
          <label for="wt-name">Name <span v-if="kind !== 'user'" class="muted">(optional)</span></label>
          <input id="wt-name" v-model="form.name" class="input" maxlength="100" autocomplete="off" :required="kind === 'user'" />
        </div>
        <div class="field">
          <label for="wt-exp">Expires after</label>
          <select id="wt-exp" v-model.number="form.expires_in" class="input">
            <option v-for="x in lifetimes" :key="x.s" :value="x.s">{{ x.l }}</option>
          </select>
        </div>
      </div>
      <div v-if="kind !== 'user'" class="field">
        <label for="wt-run">Run <span class="muted">(optional)</span></label>
        <input id="wt-run" v-model="form.run" class="input mono" maxlength="200" autocomplete="off" spellcheck="false" placeholder="ci/build#1234" />
        <p class="help small secondary">The job or session it is for. A run gets one token, and its audit records carry the run.</p>
      </div>
      <div class="field">
        <label for="wt-repos">Only these repositories <span class="muted">(optional)</span></label>
        <input id="wt-repos" v-model="form.repositories" class="input mono" autocomplete="off" spellcheck="false" :placeholder="kind === 'user' ? 'acme/app, acme/docs' : 'app, docs'" />
        <p class="help small secondary">Separated by commas or spaces. Empty: every repository {{ who }} can reach. Internal and public ones stay readable either way.</p>
      </div>
      <fieldset class="plain scopes">
        <legend>Only these scopes <span class="muted">(optional; none ticked is everything {{ who }} may do)</span></legend>
        <div v-for="g in SCOPE_GROUPS" :key="g.label" class="group">
          <p class="small strong">{{ g.label }}</p>
          <label v-for="s in g.scopes" :key="s.scope" class="choice">
            <input v-model="form.scopes" type="checkbox" :value="s.scope" />
            <span><span class="mono">{{ s.scope }}</span> <span class="help small secondary">{{ s.help }}</span></span>
          </label>
        </div>
      </fieldset>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy">Create token</button>
        <button type="button" class="btn" @click="minting = false">Cancel</button>
      </div>
    </form>
    <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>

    <ErrorState v-if="tokens.error" :error="tokens.error" />
    <Loading v-else-if="!tokens.data" />
    <p v-else-if="!live.length" class="box-empty">No tokens in use.</p>
    <ul v-else class="list" aria-label="Tokens in use">
      <li v-for="t in live" :key="t.id" class="box-row row">
        <div class="grow">
          <p>
            <strong>{{ t.name || "Token" }}</strong>
            {{ " " }}<span v-if="t.run" class="mono small secondary">{{ t.run }}</span>
          </p>
          <p class="small secondary">
            {{ narrowed(t) }} · expires <RelTime :at="t.expires_at" /> ·
            <template v-if="t.last_used_at">last used <RelTime :at="t.last_used_at" /></template><template v-else>never used</template>
          </p>
        </div>
        <button v-if="revoking !== t.id" type="button" class="btn btn-small" :aria-label="`Revoke ${t.name || 'token'}${t.run ? ' ' + t.run : ''}`" @click="revoking = t.id">
          Revoke
        </button>
        <span v-else class="field-row">
          <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="revoke(t.id)">Revoke it</button>
          <button type="button" class="btn btn-small" @click="revoking = ''">Cancel</button>
        </span>
      </li>
    </ul>
    <details v-if="past.length" class="past">
      <summary class="small secondary">{{ past.length }} revoked or expired</summary>
      <ul class="list">
        <li v-for="t in past" :key="t.id" class="box-row row small secondary">
          <span class="grow">{{ t.name || "Token" }}{{ " " }}<span v-if="t.run" class="mono">{{ t.run }}</span></span>
          <span>{{ t.revoked ? "Revoked" : "Expired" }}</span>
        </li>
      </ul>
    </details>
  </section>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
}

.h3 {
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

.fresh {
  background: var(--color-surface-inset);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.two {
  display: grid;
  grid-template-columns: 1fr 200px;
  gap: var(--space-3);
}

.plain {
  margin: 0;
  padding: 0;
  border: 0;
  min-width: 0;
}

.scopes legend {
  padding: 0;
  margin-bottom: var(--space-2);
  font-weight: var(--font-weight-semibold);
}

.group {
  margin-bottom: var(--space-2);
}

.group p {
  margin: var(--space-2) 0 var(--space-1);
}

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  padding: 2px 0;
  font-weight: normal;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.past summary {
  padding: var(--space-2) var(--space-4);
  cursor: pointer;
}
</style>
