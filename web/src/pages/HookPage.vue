<script setup lang="ts">
// One webhook: where it posts, the events it subscribes to, whether it is
// on; its signing secret, shown only when made or rotated; its deliveries,
// newest first, to redeliver; and deleting it. /hooks/new makes one.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Webhook } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { EVENT_GROUPS, fromChoice, toChoice } from "@/lib/hooks";
import { hookLink, hooksLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const id = computed(() => (route.name === "settings-hook" ? param(route.params.id) : ""));
const canWrite = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.webhooks.write"));
const path = computed(() => ({ ...repoRef.value, hook_id: id.value }));

const hook = useLoad(id, () => (id.value ? call(api.GET("/repos/{owner}/{repo}/hooks/{hook_id}", { params: { path: path.value } })) : Promise.resolve(undefined)));
const form = reactive({ url: "", all: false, groups: [] as string[], other: "", active: true, secret: "" });
function fill(h: Webhook | undefined) {
  const c = h ? toChoice(h.events) : { all: false, groups: ["push.*", "pull.*"], other: "" };
  Object.assign(form, { url: h?.url ?? "", ...c, active: h?.active ?? true, secret: "" });
}
watch(() => hook.data, fill, { immediate: true });

const busy = ref(false);
const error = ref("");
const saved = ref(false);
/** The secret, the one time the server shows it. */
const secret = ref("");
const copied = ref(false);
const chosen = computed(() => fromChoice({ all: form.all, groups: form.groups, other: form.other }));
const problem = computed(() => {
  if (!/^https:\/\/./.test(form.url.trim())) return "The address must start with https://.";
  if ("bad" in chosen.value) return `"${chosen.value.bad}" isn't an event type: lower case, like issue.opened or pull.*.`;
  if (!chosen.value.events.length) return "Choose at least one event.";
  if (!id.value && form.secret && form.secret.length < 16) return "A secret must be at least 16 characters, or leave it empty.";
  return "";
});

async function save() {
  if (problem.value || !("events" in chosen.value)) return;
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    const body = { url: form.url.trim(), events: chosen.value.events, active: form.active };
    if (!id.value) {
      const h = await call(api.POST("/repos/{owner}/{repo}/hooks", { params: { path: repoRef.value }, body: { ...body, ...(form.secret ? { secret: form.secret } : {}) } }));
      // A secret given is the caller's own; one made is shown now, once.
      if (h.secret) handOff.set(h.id, h.secret);
      await router.replace(hookLink(repoRef.value, h.id));
    } else {
      hook.data = await call(api.PATCH("/repos/{owner}/{repo}/hooks/{hook_id}", { params: { path: path.value }, body }));
      saved.value = true;
    }
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
// The new hook's page shows the secret its creation returned.
watch(id, (v) => {
  secret.value = handOff.get(v) ?? "";
  handOff.delete(v);
  copied.value = false;
}, { immediate: true });

const rotating = ref(false);
async function rotate() {
  busy.value = true;
  error.value = "";
  try {
    const h = await call(api.PATCH("/repos/{owner}/{repo}/hooks/{hook_id}", { params: { path: path.value }, body: { rotate_secret: true } }));
    secret.value = h.secret ?? "";
    copied.value = false;
    rotating.value = false;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function copy() {
  await navigator.clipboard.writeText(secret.value);
  copied.value = true;
}

const deleting = ref(false);
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/repos/{owner}/{repo}/hooks/{hook_id}", { params: { path: path.value } }));
    await router.push(hooksLink(repoRef.value));
  } catch (e) {
    error.value = failure(e);
    busy.value = false;
  }
}

// Deliveries, newest first; Refresh reads them again.
const round = ref(0);
const deliveries = usePaged(
  () => `${id.value}#${round.value}`,
  (cursor) =>
    id.value
      ? call(api.GET("/repos/{owner}/{repo}/hooks/{hook_id}/deliveries", { params: { path: path.value, query: { limit: 30, ...(cursor ? { cursor } : {}) } } }))
      : Promise.resolve({ items: [] }),
);
const redelivering = ref("");
async function redeliver(deliveryId: string) {
  redelivering.value = deliveryId;
  error.value = "";
  try {
    const d = await call(api.POST("/repos/{owner}/{repo}/hooks/{hook_id}/deliveries/{delivery_id}/redeliver", { params: { path: { ...path.value, delivery_id: deliveryId } } }));
    const i = deliveries.items.findIndex((x) => x.id === d.id);
    if (i >= 0) deliveries.items[i] = d;
  } catch (e) {
    error.value = failure(e);
  } finally {
    redelivering.value = "";
  }
}
const stateLook = {
  delivered: { icon: "check", cls: "text-success", word: "Delivered" },
  failed: { icon: "x", cls: "text-danger", word: "Failed" },
  pending: { icon: "dot-fill", cls: "text-attention", word: "Pending" },
} as const;
</script>

<script lang="ts">
// Hook id → the secret its creation returned, for the page it lands on.
const handOff = new Map<string, string>();
</script>

<template>
  <div class="stack">
    <p><RouterLink :to="hooksLink(repoRef)" class="small"><Icon name="arrow-left" :size="12" /> Webhooks</RouterLink></p>
    <ErrorState v-if="hook.error" :error="hook.error" />
    <Loading v-else-if="id && !hook.data" />
    <template v-else>
      <section v-if="secret" class="box secret" aria-labelledby="secret-h" role="status">
        <h2 id="secret-h" class="box-header h"><Icon name="key" />Copy the signing secret now</h2>
        <div class="pad stack-sm">
          <p class="small">It won't be shown again. Your receiver checks each delivery's signature with it.</p>
          <div class="field-row">
            <label for="hk-secret" class="sr-only">Signing secret</label>
            <input id="hk-secret" :value="secret" class="input mono grow" readonly @focus="($event.target as HTMLInputElement).select()" />
            <button type="button" class="btn" @click="copy"><Icon name="copy" />{{ copied ? "Copied" : "Copy" }}</button>
          </div>
          <p><button type="button" class="btn btn-small" @click="secret = ''">I've saved it</button></p>
        </div>
      </section>

      <form class="box" aria-labelledby="hook-h" @submit.prevent="save">
        <h2 id="hook-h" class="box-header h">{{ id ? "Webhook" : "Add a webhook" }}</h2>
        <fieldset class="pad stack-sm plain" :disabled="!canWrite || busy">
          <div class="field">
            <label for="hk-url">Payload address</label>
            <input id="hk-url" v-model="form.url" class="input mono" type="url" required maxlength="2000" placeholder="https://example.com/hooks/hagane" autocomplete="off" spellcheck="false" />
            <p class="help small secondary">HTTPS, at a public address.</p>
          </div>
          <fieldset class="field">
            <legend>Events</legend>
            <label class="choice"><input v-model="form.all" type="radio" :value="true" /><span><strong>Everything</strong> <span class="help">Every event the repo has, now and later.</span></span></label>
            <label class="choice"><input v-model="form.all" type="radio" :value="false" /><span><strong>Let me choose</strong></span></label>
            <div v-if="!form.all" class="groups">
              <label v-for="g in EVENT_GROUPS" :key="g.pattern" class="choice">
                <input v-model="form.groups" type="checkbox" :value="g.pattern" />
                <span><strong>{{ g.label }}</strong> <span class="help">{{ g.help }} <code>{{ g.pattern }}</code></span></span>
              </label>
              <div class="field other">
                <label for="hk-other">Other event types</label>
                <input id="hk-other" v-model="form.other" class="input mono" placeholder="issue.opened pull.merged" autocomplete="off" spellcheck="false" />
                <p class="help small secondary">Exact types or families, separated by spaces.</p>
              </div>
            </div>
          </fieldset>
          <div v-if="!id" class="field">
            <label for="hk-secret-in">Signing secret <span class="muted">(optional)</span></label>
            <input id="hk-secret-in" v-model="form.secret" class="input mono" type="password" autocomplete="new-password" maxlength="256" />
            <p class="help small secondary">Leave it empty and Hagane makes one, shown to you once.</p>
          </div>
          <label class="choice"><input v-model="form.active" type="checkbox" /><span><strong>Active</strong> <span class="help">Off, it keeps its settings and is sent nothing.</span></span></label>
          <div v-if="canWrite" class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="busy || !!problem">{{ id ? "Save" : "Add webhook" }}</button>
            <span v-if="problem && form.url" class="small text-danger">{{ problem }}</span>
            <span v-if="saved" class="small text-success" role="status">Saved.</span>
          </div>
        </fieldset>
      </form>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>

      <section v-if="id" class="box" aria-labelledby="dl-h">
        <header class="box-header head">
          <h2 id="dl-h" class="h">Recent deliveries</h2>
          <button type="button" class="btn btn-small" :disabled="deliveries.loading" @click="round++"><Icon name="sync" />Refresh</button>
        </header>
        <ErrorState v-if="deliveries.error" :error="deliveries.error" />
        <Loading v-else-if="deliveries.loading" />
        <p v-else-if="!deliveries.items.length" class="box-empty">Nothing sent yet: deliveries start with the next event.</p>
        <ul v-else class="list">
          <li v-for="d in deliveries.items" :key="d.id" class="box-row delivery">
            <Icon :name="stateLook[d.state].icon" :class="stateLook[d.state].cls" :label="stateLook[d.state].word" />
            <div class="main">
              <p>
                <span class="mono strong">{{ d.event_type }}</span>
                <span class="secondary small">
                  · {{ stateLook[d.state].word }}<template v-if="d.last_status"> ({{ d.last_status }})</template>
                  · {{ d.attempts === 1 ? "1 attempt" : `${d.attempts} attempts` }}<template v-if="d.duration_ms != null"> · {{ d.duration_ms }} ms</template>
                  <template v-if="d.state === 'pending' && d.next_attempt_at"> · next <RelTime :at="d.next_attempt_at" /></template>
                </span>
              </p>
              <p v-if="d.last_error" class="small text-danger ellipsis" :title="d.last_error">{{ d.last_error }}</p>
              <p class="small muted"><span class="mono" :title="`webhook-id ${d.event_id}`">{{ d.event_id.slice(0, 8) }}</span> · <RelTime :at="d.created_at" /></p>
            </div>
            <button v-if="canWrite && d.state !== 'pending'" type="button" class="btn btn-small" :disabled="!!redelivering" @click="redeliver(d.id)">
              {{ redelivering === d.id ? "Queuing…" : "Redeliver" }}
            </button>
          </li>
        </ul>
        <LoadMore v-if="deliveries.next" :loading="deliveries.loadingMore" @more="deliveries.more" />
      </section>

      <section v-if="id && canWrite" class="box danger" aria-labelledby="hz-h">
        <h2 id="hz-h" class="box-header h">Secret and removal</h2>
        <div class="pad stack-sm">
          <div class="row">
            <p><strong>Rotate the secret</strong><br /><span class="small secondary">A new one signs from now on; the old stops at once.</span></p>
            <button v-if="!rotating" type="button" class="btn" @click="rotating = true">Rotate…</button>
            <span v-else class="field-row">
              <button type="button" class="btn btn-danger" :disabled="busy" @click="rotate">Rotate now</button>
              <button type="button" class="btn" @click="rotating = false">Cancel</button>
            </span>
          </div>
          <div class="row">
            <p><strong>Delete this webhook</strong><br /><span class="small secondary">It stops at once, with its deliveries.</span></p>
            <button v-if="!deleting" type="button" class="btn" @click="deleting = true">Delete…</button>
            <span v-else class="field-row">
              <button type="button" class="btn btn-danger" :disabled="busy" @click="remove">Delete webhook</button>
              <button type="button" class="btn" @click="deleting = false">Cancel</button>
            </span>
          </div>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.pad {
  padding: var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm p,
.main p {
  margin: 0;
}

.groups {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin-left: var(--space-6);
}

.other {
  margin-top: var(--space-2);
}

.grow {
  flex: 1;
  min-width: 0;
}

.secret {
  border-color: var(--color-accent-border);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.delivery {
  gap: var(--space-3);
  align-items: flex-start;
}

.main {
  flex: 1;
  min-width: 0;
}

.row {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
}
</style>
