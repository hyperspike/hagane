<script setup lang="ts">
// One abuse report in a triage queue, or in your own list: what it's
// about, who said what, and, for those who triage it while it's open,
// resolve (with an action), dismiss, and for maintainers escalate.
import { computed, reactive } from "vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { ACTION_DONE, ACTION_WORDS, ROUTE_WORDS, actionsFor, categoryLabel, targetLink, type AbuseAction, type AbuseReport } from "@/lib/moderation";

const props = defineProps<{
  report: AbuseReport;
  /** Who's looking: the repo's maintainers, the enterprise's admins, or someone who only reads it (its reporter, an admin who may not decide). */
  as: "maintainer" | "admin" | "viewer";
  busy?: boolean;
  error?: string | undefined;
}>();
const emit = defineEmits<{
  decide: [body: { state: "resolved" | "dismissed"; action: AbuseAction; note: string }];
  escalate: [];
}>();

const r = computed(() => props.report);
const link = computed(() => targetLink(r.value.target));
const actions = computed(() => actionsFor(r.value, props.as === "admin"));
const triager = computed(() => props.as !== "viewer");
const form = reactive({ open: false, action: "none" as AbuseAction, note: "" });
function decide(state: "resolved" | "dismissed") {
  emit("decide", { state, action: state === "resolved" ? form.action : "none", note: form.note.trim() });
}
const stateWords: Record<AbuseReport["state"], string> = { open: "Open", resolved: "Resolved", dismissed: "Dismissed" };
const id = computed(() => `ar-${r.value.id}`);
</script>

<template>
  <li class="row report" :aria-labelledby="`${id}-h`">
    <Icon name="alert" :class="r.state === 'open' ? 'text-attention' : 'muted'" />
    <div class="grow stack-s">
      <p :id="`${id}-h`">
        <strong>{{ categoryLabel(r.category) }}</strong> ·
        <RouterLink v-if="link" :to="link" class="mono">{{ r.target.label }}</RouterLink><span v-else class="mono">{{ r.target.label }}</span>
        <span class="muted small"> ({{ r.target.kind }})</span>
        <span class="tag tag-outline">{{ stateWords[r.state] }}</span>
      </p>
      <p class="small secondary">
        <template v-if="r.reporter">Reported by <strong>{{ r.reporter }}</strong></template><template v-else>Reported</template>
        <RelTime :at="r.created_at" /><template v-if="r.subject">, about <strong>{{ r.subject }}</strong></template>; with {{ ROUTE_WORDS[r.route] }}.
      </p>
      <p v-if="r.details" class="small text">{{ r.details }}</p>
      <blockquote v-if="r.excerpt" class="small excerpt" aria-label="What was reported, as it was then">{{ r.excerpt }}</blockquote>
      <p v-if="r.state !== 'open'" class="small secondary">
        {{ stateWords[r.state] }}<template v-if="r.decided_by"> by {{ r.decided_by }}</template>
        <RelTime v-if="r.decided_at" :at="r.decided_at" /><template v-if="ACTION_DONE[r.action]">, who {{ ACTION_DONE[r.action] }}</template>.
        <template v-if="r.note"><br /><q>{{ r.note }}</q></template>
      </p>
      <template v-if="triager && r.state === 'open'">
        <div v-if="!form.open" class="field-row">
          <button type="button" class="btn btn-small" @click="form.open = true">Decide</button>
          <button v-if="as === 'maintainer' && r.route === 'maintainers'" type="button" class="btn btn-small" :disabled="busy" @click="emit('escalate')">
            Hand to the admins
          </button>
        </div>
        <form v-else class="decide stack-s" @submit.prevent="decide('resolved')">
          <div class="field">
            <label :for="`${id}-action`" class="label">And then</label>
            <select :id="`${id}-action`" v-model="form.action" class="input input-small">
              <option v-for="a in actions" :key="a" :value="a">{{ ACTION_WORDS[a] }}</option>
            </select>
          </div>
          <div class="field">
            <label :for="`${id}-note`" class="label">Note</label>
            <input :id="`${id}-note`" v-model="form.note" class="input input-small" maxlength="2000" placeholder="For the audit log and the other triagers" />
          </div>
          <div class="field-row">
            <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Resolve</button>
            <button type="button" class="btn btn-small" :disabled="busy || form.action !== 'none'" @click="decide('dismissed')">Dismiss</button>
            <button type="button" class="btn btn-small" @click="form.open = false">Cancel</button>
          </div>
        </form>
      </template>
      <p v-if="error" class="small text-danger" role="alert">{{ error }}</p>
    </div>
  </li>
</template>

<style scoped>
.report {
  align-items: flex-start;
}

.report p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.stack-s {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.text,
.excerpt {
  white-space: pre-wrap;
  word-break: break-word;
}

.excerpt {
  margin: 0;
  padding-left: var(--space-2);
  border-left: 3px solid var(--color-border-default);
  color: var(--color-text-secondary);
}

.decide {
  max-width: 32rem;
  gap: var(--space-2);
}
</style>
