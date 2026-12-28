<script setup lang="ts">
// Enterprise settings › Impersonation (docs/design/impersonation-and-abuse.md):
// see Hagane as someone, for a reason and up to an hour, to help them.
// They're told at once; it's read-only unless you may act and ask to; and
// their credentials, tokens, keys and security settings stay out of reach.
// Below, every impersonation, newest first, with End for an active one.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import LoadMore from "@/components/LoadMore.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call } from "@/lib/load";
import { IMPERSONATION_LENGTHS, MIN_IMPERSONATION_REASON } from "@/lib/moderation";
import { failure } from "@/lib/mutate";
import { lengthWords, timeLeft } from "@/lib/overrides";
import { usePaged } from "@/lib/paged";
import type { components } from "@/api/schema";

type Impersonation = components["schemas"]["Impersonation"];

const { slug, can } = useEnterprise();
const path = computed(() => ({ enterprise: slug.value }));
const active = ref(true);
const round = ref(0);
const list = usePaged(
  () => `${slug.value}#${active.value}#${round.value}`,
  (cursor) => call(api.GET("/enterprises/{enterprise}/impersonations", { params: { path: path.value, query: { ...(active.value ? { active: true } : {}), limit: 50, ...(cursor ? { cursor } : {}) } } })),
);

const form = reactive({ login: "", reason: "", minutes: 30, mode: "read" as "read" | "act", busy: false, error: "" });
const ready = computed(() => form.login.trim() && form.reason.trim().length >= MIN_IMPERSONATION_REASON);
async function start() {
  form.busy = true;
  form.error = "";
  try {
    await call(
      api.POST("/enterprises/{enterprise}/impersonations", {
        params: { path: path.value },
        body: { login: form.login.trim(), reason: form.reason.trim(), minutes: form.minutes, mode: form.mode },
      }),
    );
    // Your browser session is theirs now: a full load sees Hagane as them.
    window.location.assign(`/${encodeURIComponent(form.login.trim())}`);
  } catch (e) {
    form.error = failure(e);
    form.busy = false;
  }
}

const error = ref("");
const ending = ref("");
async function end(i: Impersonation) {
  error.value = "";
  ending.value = i.id;
  try {
    await call(api.POST("/enterprises/{enterprise}/impersonations/{impersonation_id}/end", { params: { path: { ...path.value, impersonation_id: i.id } } }));
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    ending.value = "";
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Impersonation</h2>
      <p class="secondary small intro">
        See Hagane as someone in the enterprise, to help them with what they see. It lasts up to an hour and can't be extended. They're told at once, by email and on
        their security page, with your reason; everything you do is audited as you, on their behalf. Their credentials, tokens, keys and security settings are never in
        reach.
      </p>
    </div>

    <form v-if="can('enterprise.impersonation.write')" class="box" aria-labelledby="im-new" @submit.prevent="start">
      <div class="box-header"><h3 id="im-new" class="hh">Impersonate someone</h3></div>
      <div class="box-body stack">
        <div class="field">
          <label for="im-login" class="label">Login</label>
          <input id="im-login" v-model="form.login" class="input" autocomplete="off" spellcheck="false" required placeholder="a person, not a bot or an agent" />
        </div>
        <div class="field">
          <label for="im-reason" class="label">Reason</label>
          <textarea id="im-reason" v-model="form.reason" class="input" rows="3" maxlength="2000" required placeholder="The ticket, and what you need to see." />
          <p class="help">At least {{ MIN_IMPERSONATION_REASON }} characters. They read it, and so does the audit log.</p>
        </div>
        <div class="row-fields">
          <div class="field">
            <label for="im-minutes" class="label">For</label>
            <select id="im-minutes" v-model.number="form.minutes" class="input">
              <option v-for="m in IMPERSONATION_LENGTHS" :key="m" :value="m">{{ lengthWords(m) }}</option>
            </select>
          </div>
          <fieldset class="field">
            <legend class="label">Mode</legend>
            <label class="choice"><input v-model="form.mode" type="radio" value="read" /> <span><strong>Read-only</strong> <span class="help">You see what they see; nothing you do changes anything.</span></span></label>
            <label class="choice" :class="{ muted: !can('enterprise.impersonation.act') }">
              <input v-model="form.mode" type="radio" value="act" :disabled="!can('enterprise.impersonation.act')" />
              <span><strong>Act as them</strong> <span class="help">You may change what they may, except their account and security. Needs enterprise.impersonation.act.</span></span>
            </label>
          </fieldset>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
        <div><button type="submit" class="btn btn-primary" :disabled="form.busy || !ready"><Icon name="eye" />Start impersonating</button></div>
      </div>
    </form>

    <section class="box" aria-labelledby="im-h">
      <div class="box-header bar"><h3 id="im-h" class="hh">Impersonations</h3></div>
      <nav class="tabs inset" aria-label="Impersonations">
        <button type="button" class="tab" :class="{ active }" :aria-pressed="active" @click="active = true">Active</button>
        <button type="button" class="tab" :class="{ active: !active }" :aria-pressed="!active" @click="active = false">All</button>
      </nav>
      <p v-if="error" class="pad text-danger" role="alert">{{ error }}</p>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="list.loading" />
      <p v-else-if="!list.items.length" class="box-empty">{{ active ? "No one is being impersonated." : "No impersonations yet." }}</p>
      <ul v-else class="list">
        <li v-for="i in list.items" :key="i.id" class="row item">
          <Icon name="eye" :class="i.active ? 'text-attention' : 'muted'" />
          <div class="grow">
            <p>
              <strong>{{ i.admin }}</strong> as <strong>{{ i.subject }}</strong>
              <span class="tag tag-outline">{{ i.mode === "act" ? "acting" : "read-only" }}</span>
              <span v-if="i.active" class="tag tag-outline">{{ timeLeft(i.ends_at) }}</span>
            </p>
            <p class="small reason">{{ i.reason }}</p>
            <p class="small secondary">
              Started <RelTime :at="i.started_at" />;
              <template v-if="i.ended_at">ended by {{ i.ended_by }} <RelTime :at="i.ended_at" /></template>
              <template v-else-if="i.active">ends <RelTime :at="i.ends_at" /></template>
              <template v-else>ended on its own <RelTime :at="i.ends_at" /></template>.
            </p>
          </div>
          <button
            v-if="i.active && can('enterprise.impersonation.write')"
            type="button"
            class="btn btn-small"
            :disabled="ending === i.id"
            :aria-label="`End ${i.admin}'s impersonation of ${i.subject}`"
            @click="end(i)"
          >
            End it
          </button>
        </li>
      </ul>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.item {
  align-items: flex-start;
}

.item p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.reason {
  white-space: pre-wrap;
  word-break: break-word;
}

.row-fields {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-4);
}
</style>
