<script setup lang="ts">
// Enterprise settings › Retention and legal holds: how long deleted
// repositories and branches stay restorable, and holds that keep anything
// they cover from being purged (and the audit log from being pruned)
// until they're released. Holds can't be changed or deleted. Also how
// long direct conversations keep chat messages, since no org owns them.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import HoldExports from "@/components/settings/HoldExports.vue";
import ChatRetentionChoice from "@/components/settings/ChatRetentionChoice.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Hold = components["schemas"]["LegalHold"];
type Scope = Hold["scope"];
const { slug, can } = useEnterprise();
const path = computed(() => ({ enterprise: slug.value }));

// Retention.
const retention = useLoad(
  slug,
  () => (can("enterprise.retention.read") ? call(api.GET("/enterprises/{enterprise}/retention", { params: { path: path.value } })) : Promise.resolve(null)),
);
const days = ref(90);
const editing = ref(false);
const retError = ref("");
async function saveRetention() {
  retError.value = "";
  try {
    retention.data = await call(api.PUT("/enterprises/{enterprise}/retention", { params: { path: path.value }, body: { deleted_retention_days: days.value } }));
    editing.value = false;
  } catch (e) {
    retError.value = failure(e);
  }
}

// Direct conversations' chat retention.
const chatRetention = useLoad(slug, async () => {
  if (!can("enterprise.retention.read")) return null;
  const r = await call(api.GET("/enterprises/{enterprise}/chat-retention", { params: { path: path.value } }));
  directDays.value = r.direct_days ?? null;
  return r;
});
const directDays = ref<number | null>(null);
const chatForm = ref({ busy: false, error: "", done: false });
async function saveChatRetention() {
  if (directDays.value != null && !confirm("Direct messages older than this are deleted for good at the next round, deleted ones included, unless a legal hold keeps them. Save?")) return;
  chatForm.value = { busy: true, error: "", done: false };
  try {
    chatRetention.data = await call(api.PUT("/enterprises/{enterprise}/chat-retention", { params: { path: path.value }, body: { direct_days: directDays.value } }));
    chatForm.value.done = true;
  } catch (e) {
    chatForm.value.error = failure(e);
  } finally {
    chatForm.value.busy = false;
  }
}

// Holds.
const state = ref<"active" | "released">("active");
const round = ref(0);
const holds = useLoad(
  () => `${slug.value}#${state.value}#${round.value}`,
  () => (can("enterprise.holds.read") ? call(api.GET("/enterprises/{enterprise}/legal-holds", { params: { path: path.value, query: { state: state.value } } })) : Promise.resolve(null)),
);
const SCOPES: Record<Scope, string> = {
  enterprise: "Everything in the enterprise",
  org: "An organization: its repositories (also those it transferred away), bots and agents",
  repo: "A repository, under whatever name it has since",
  user: "A user, bot or agent, and a user's agents",
};
const covers = (h: Hold) =>
  h.scope === "enterprise" ? "The whole enterprise" : h.scope === "org" ? `Organization ${h.org}` : h.scope === "repo" ? `Repository ${h.org}/${h.repo}` : `User ${h.user}`;
const placing = ref(false);
const form = reactive({ scope: "repo" as Scope, org: "", repo: "", user: "", reason: "" });
const holdError = ref("");
const busy = ref(false);
async function place() {
  holdError.value = "";
  busy.value = true;
  try {
    const target = form.repo.trim().split("/");
    await call(
      api.POST("/enterprises/{enterprise}/legal-holds", {
        params: { path: path.value },
        body: {
          scope: form.scope,
          reason: form.reason.trim(),
          ...(form.scope === "org" ? { org: form.org.trim() } : {}),
          ...(form.scope === "repo" ? { org: target[0] ?? "", repo: target[1] ?? "" } : {}),
          ...(form.scope === "user" ? { user: form.user.trim() } : {}),
        },
      }),
    );
    Object.assign(form, { org: "", repo: "", user: "", reason: "" });
    placing.value = false;
    state.value = "active";
    round.value++;
  } catch (e) {
    holdError.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function release(h: Hold) {
  if (!confirm(`Release the hold on ${covers(h).toLowerCase()}? What it covered is purged as usual again, unless another hold covers it.`)) return;
  holdError.value = "";
  try {
    await call(api.POST("/enterprises/{enterprise}/legal-holds/{hold_id}/release", { params: { path: { ...path.value, hold_id: h.id } } }));
    round.value++;
  } catch (e) {
    holdError.value = failure(e);
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Retention and legal holds</h2>
      <p class="secondary small intro">Deleted repositories and branches can be restored for a while, then they're purged, unless a legal hold covers them.</p>
    </div>

    <section v-if="can('enterprise.retention.read')" class="box" aria-labelledby="eh-ret-h">
      <h3 id="eh-ret-h" class="box-header hh">Retention</h3>
      <ErrorState v-if="retention.error" :error="retention.error" />
      <Loading v-else-if="!retention.data" />
      <div v-else class="pad stack-sm">
        <p v-if="!editing">
          Deleted repositories and branches stay restorable for <strong>{{ retention.data.deleted_retention_days }} days</strong>.
          <button v-if="can('enterprise.retention.write')" type="button" class="btn btn-small" @click="(days = retention.data.deleted_retention_days), (editing = true), (retError = '')">
            <Icon name="pencil" />Change
          </button>
        </p>
        <form v-else class="field-row" aria-label="Retention" @submit.prevent="saveRetention">
          <label for="eh-days">Restorable for</label>
          <input id="eh-days" v-model.number="days" type="number" min="7" max="3650" class="input days" required />
          <span>days</span>
          <button type="submit" class="btn btn-primary">Save</button>
          <button type="button" class="btn" @click="editing = false">Cancel</button>
        </form>
        <p v-if="retError" class="text-danger" role="alert">{{ retError }}</p>
      </div>
    </section>

    <section v-if="can('enterprise.retention.read')" class="box" aria-labelledby="eh-chat-h">
      <h3 id="eh-chat-h" class="box-header hh">Direct messages</h3>
      <ErrorState v-if="chatRetention.error" :error="chatRetention.error" />
      <Loading v-else-if="!chatRetention.data" />
      <form v-else class="pad stack-sm" aria-label="Direct messages' retention" @submit.prevent="saveChatRetention">
        <fieldset class="plain stack-sm" :disabled="chatForm.busy || !can('enterprise.retention.write')">
          <ChatRetentionChoice
            id="eh-direct"
            v-model="directDays"
            label="Chat messages in direct conversations"
            help="No organization owns a direct conversation, so the enterprise sets how long its messages are kept. Organizations set their channels' and threads' own. Deleting takes a message's edits, reactions and attachments with it, deleted messages included. A legal hold on the enterprise or anyone in a conversation keeps all of it."
          />
          <div v-if="can('enterprise.retention.write')" class="form-actions">
            <button type="submit" class="btn btn-primary" :disabled="directDays === (chatRetention.data.direct_days ?? null)">Save</button>
            <span v-if="chatForm.done" class="small text-success" role="status">Saved.</span>
          </div>
          <p v-if="chatForm.error" class="text-danger" role="alert">{{ chatForm.error }}</p>
        </fieldset>
      </form>
    </section>

    <section v-if="can('enterprise.holds.read')" class="box" aria-labelledby="eh-holds-h">
      <div class="box-header bar">
        <h3 id="eh-holds-h" class="hh">Legal holds</h3>
        <button v-if="can('enterprise.holds.write') && !placing" type="button" class="btn btn-small" @click="(placing = true), (holdError = '')"><Icon name="lock" />Place a hold</button>
      </div>
      <form v-if="placing" class="pad stack-sm add" aria-label="Place a legal hold" @submit.prevent="place">
        <div class="field">
          <span class="label">It covers</span>
          <label v-for="(l, s) in SCOPES" :key="s" class="choice"><input v-model="form.scope" type="radio" name="eh-scope" :value="s" /> {{ l }}</label>
        </div>
        <div v-if="form.scope === 'org'" class="field">
          <label for="eh-org">Organization</label>
          <input id="eh-org" v-model="form.org" class="input mono narrow-input" required autocomplete="off" spellcheck="false" />
        </div>
        <div v-if="form.scope === 'repo'" class="field">
          <label for="eh-repo">Repository</label>
          <input id="eh-repo" v-model="form.repo" class="input mono narrow-input" required pattern="[^\/]+\/[^\/]+" placeholder="org/name" autocomplete="off" spellcheck="false" />
        </div>
        <div v-if="form.scope === 'user'" class="field">
          <label for="eh-user">Login</label>
          <input id="eh-user" v-model="form.user" class="input mono narrow-input" required autocomplete="off" spellcheck="false" />
          <p class="help small secondary">Live or deleted.</p>
        </div>
        <div class="field">
          <label for="eh-reason">Reason</label>
          <textarea id="eh-reason" v-model="form.reason" class="input" rows="2" required maxlength="2000" />
          <p class="help small secondary">The matter it's for. Only those who can read holds see it. A hold can't be changed, only released.</p>
        </div>
        <div class="field-row">
          <button type="submit" class="btn btn-primary" :disabled="busy">Place hold</button>
          <button type="button" class="btn" @click="placing = false">Cancel</button>
        </div>
      </form>
      <p v-if="holdError" class="pad text-danger" role="alert">{{ holdError }}</p>
      <nav class="tabs inset" aria-label="Legal holds">
        <button type="button" class="tab" :class="{ active: state === 'active' }" :aria-pressed="state === 'active'" @click="state = 'active'">Active</button>
        <button type="button" class="tab" :class="{ active: state === 'released' }" :aria-pressed="state === 'released'" @click="state = 'released'">Released</button>
      </nav>
      <ErrorState v-if="holds.error" :error="holds.error" />
      <Loading v-else-if="!holds.data" />
      <p v-else-if="!holds.data.items.length" class="box-empty">{{ state === "active" ? "No active holds." : "No released holds." }}</p>
      <ul v-else class="list">
        <li v-for="h in holds.data.items" :key="h.id" class="row hold">
          <Icon :name="h.released_at ? 'unlock' : 'lock'" :class="h.released_at ? 'muted' : 'text-attention'" />
          <div class="grow">
            <p class="strong">{{ covers(h) }}</p>
            <p class="small">{{ h.reason }}</p>
            <p class="small secondary">
              Placed by {{ h.created_by }} <RelTime :at="h.created_at" /><template v-if="h.released_at">; released by {{ h.released_by }} <RelTime :at="h.released_at" /></template>.
            </p>
            <!-- A hold on a user or the enterprise keeps direct conversations; one on an org or a repo, none. -->
            <HoldExports v-if="h.scope === 'user' || h.scope === 'enterprise'" :enterprise="slug" :hold="h" :can-write="can('enterprise.holds.write')" />
          </div>
          <button v-if="!h.released_at && can('enterprise.holds.write')" type="button" class="btn btn-small" :aria-label="`Release the hold on ${covers(h)}`" @click="release(h)">Release</button>
        </li>
      </ul>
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

.bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.plain {
  margin: 0;
  border: 0;
  padding: 0;
  min-width: 0;
}

.add {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.label {
  font-weight: var(--font-weight-semibold);
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}

.days {
  width: 90px;
}

.narrow-input {
  max-width: 320px;
}

.inset {
  padding: 0 var(--space-4);
}

.tab {
  border-top: 0;
  border-right: 0;
  border-left: 0;
  background: none;
  font: inherit;
  cursor: pointer;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
