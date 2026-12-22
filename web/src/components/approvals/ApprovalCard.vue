<script setup lang="ts">
// One approval request: which agent asks to do what, where, with the
// request in full; when it expires or how it was decided; and, for the
// human it acts for while it's pending, Approve and Reject with a reason.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { Approval } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { refreshPending } from "@/lib/approvalCount";
import { describe } from "@/lib/approvals";
import { ownerLink } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { session } from "@/lib/session";

const props = defineProps<{ a: Approval; open?: boolean }>();
const emit = defineEmits<{ decided: [a: Approval] }>();
const d = computed(() => describe(props.a));
const mine = computed(() => props.a.on_behalf_of === session.user?.login);
const expired = computed(() => props.a.state === "pending" && Date.parse(props.a.expires_at) <= Date.now());
const canDecide = computed(() => mine.value && props.a.state === "pending" && !expired.value);
const reason = ref("");
const busy = ref(false);
const error = ref("");
async function decide(approve: boolean) {
  busy.value = true;
  error.value = "";
  try {
    const opts = { params: { path: { approval_id: props.a.id } }, body: reason.value.trim() ? { reason: reason.value.trim() } : {} };
    const out = await call(approve ? api.POST("/approvals/{approval_id}/approve", opts) : api.POST("/approvals/{approval_id}/reject", opts));
    void refreshPending(true);
    emit("decided", out);
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const stateWords: Record<string, string> = { pending: "Waiting", approved: "Approved", rejected: "Rejected", expired: "Expired", used: "Done" };
const body = computed(() => (props.a.body && Object.keys(props.a.body).length ? JSON.stringify(props.a.body, null, 2) : ""));
</script>

<template>
  <article class="box approval" :aria-labelledby="`ap-${a.id}`">
    <header class="box-header head">
      <Avatar :name="a.agent" :size="20" />
      <h3 :id="`ap-${a.id}`" class="h">
        <RouterLink :to="{ name: 'approval', params: { id: a.id } }" class="link-plain">{{ d.what }}</RouterLink>
      </h3>
      <span class="tag tag-outline state" :class="expired ? 'expired' : a.state">{{ expired ? "Expired" : stateWords[a.state] }}</span>
    </header>
    <div class="pad stack-sm">
      <p class="small">
        <strong>{{ a.agent }}</strong>{{ " " }}<span class="secondary">asks, for</span>{{ " " }}<RouterLink :to="ownerLink(a.on_behalf_of)">{{ a.on_behalf_of }}</RouterLink
        ><template v-if="d.where">, in <RouterLink v-if="d.href" :to="d.href">{{ d.where }}</RouterLink><template v-else>{{ d.where }}</template></template
        >. <span class="secondary">Requested <RelTime :at="a.requested_at" /><template v-if="a.state === 'pending' && !expired">; expires <RelTime :at="a.expires_at" /></template>.</span>
      </p>
      <p v-if="a.decided_by" class="small">
        <Icon :name="a.state === 'rejected' ? 'x' : 'check'" :class="a.state === 'rejected' ? 'text-danger' : 'text-success'" :size="12" />
        {{ a.state === "rejected" ? "Rejected" : "Approved" }} by {{ a.decided_by }}<template v-if="a.decided_at"> <RelTime :at="a.decided_at" /></template
        ><template v-if="a.reason">: “{{ a.reason }}”</template><template v-if="a.state === 'used'">; the agent has since done it</template>.
      </p>
      <details :open="open">
        <summary class="small secondary">The request</summary>
        <p class="small mono req">{{ a.method }} {{ a.path }}</p>
        <pre v-if="body" class="small mono body">{{ body }}</pre>
        <p class="small secondary">Operation <span class="mono">{{ a.operation }}</span>. Approving lets the agent repeat exactly this call, once; it is still checked against what it and you may do.</p>
      </details>
      <form v-if="canDecide" class="stack-sm" :aria-label="`Decide: ${d.what}`" @submit.prevent>
        <label :for="`ap-r-${a.id}`" class="sr-only">Reason (optional)</label>
        <input :id="`ap-r-${a.id}`" v-model="reason" class="input" maxlength="1024" placeholder="Reason (optional)" />
        <div class="field-row">
          <button type="button" class="btn btn-primary" :disabled="busy" @click="decide(true)"><Icon name="check" />Approve</button>
          <button type="button" class="btn btn-danger" :disabled="busy" @click="decide(false)"><Icon name="x" />Reject</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </form>
    </div>
  </article>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.h {
  flex: 1;
  min-width: 0;
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-3) var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.stack-sm p {
  margin: 0;
}

.req {
  margin: var(--space-2) 0 0;
  word-break: break-all;
}

.body {
  margin: var(--space-2) 0;
  padding: var(--space-2);
  overflow-x: auto;
  border-radius: var(--radius-default);
  background: var(--color-surface-inset);
}

details p:last-child {
  margin-top: var(--space-1);
}

.state.pending {
  color: var(--color-attention-text);
}

.state.approved,
.state.used {
  color: var(--color-success-text);
}

.state.rejected {
  color: var(--color-danger-text);
}
</style>
