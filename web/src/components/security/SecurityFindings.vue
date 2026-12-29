<script setup lang="ts">
// An enterprise's or org's security findings: open first, each opened for
// its evidence (audited in works-council mode), and decided: dismissed as
// a false alarm, confirmed, or resolved. Its actor goes to People, to be
// frozen or have a credential revoked.
import { computed, reactive, ref } from "vue";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { decide, getFinding, listFindings, scopeKey, type Decision, type FindingQuery, type SecurityScope } from "@/lib/securityCalls";

type Finding = components["schemas"]["SecurityFinding"];

const props = defineProps<{ scope: SecurityScope; canWrite: boolean }>();
const emit = defineEmits<{ person: [login: string] }>();

const state = ref<FindingQuery["state"] | "">("open");
const round = ref(0);
const findings = usePaged(
  () => `${scopeKey(props.scope)}#findings#${state.value}#${round.value}`,
  (cursor) => listFindings(props.scope, { ...(state.value ? { state: state.value } : {}), ...(cursor ? { cursor } : {}) }),
);

const opened = reactive(new Map<string, Finding>());
const openError = ref("");
async function open(f: Finding) {
  if (opened.has(f.id)) {
    opened.delete(f.id);
    return;
  }
  openError.value = "";
  try {
    opened.set(f.id, await getFinding(props.scope, f.id));
  } catch (e) {
    openError.value = failure(e);
  }
}

const deciding = ref("");
const note = ref("");
const busy = ref(false);
const error = ref("");
async function run(f: Finding, d: Decision) {
  busy.value = true;
  error.value = "";
  try {
    await decide(props.scope, f.id, d, note.value.trim());
    deciding.value = "";
    note.value = "";
    opened.delete(f.id);
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

const responses: Record<string, string> = {
  notified: "Notified",
  froze_credential: "Froze the credential",
  froze_principal: "Froze the account",
  revoked_ssf_token: "Revoked the Shared Signals receiver's token",
  throttled: "Throttled",
  refused: "Call refused",
};
const title = (f: Finding) => f.rule_name || f.rule.replaceAll("-", " ").replace(/^./, (c) => c.toUpperCase());
const severityClass = (s: string) => (s === "critical" || s === "high" ? "text-danger" : s === "medium" ? "text-attention" : "muted");
// A first_seen finding's baseline is its value, said once.
const summaryLines = (f: Finding) =>
  Object.entries(f.evidence.summary)
    .filter(([k, v]) => k !== "withheld" && !(k === "baseline" && v === f.evidence.summary.value))
    .map(([k, v]) => `${k.replaceAll("_", " ")}: ${Array.isArray(v) ? v.join(", ") : typeof v === "object" ? JSON.stringify(v) : String(v)}`);
const withheld = computed(() => findings.items.some((f) => f.evidence.summary.withheld === true));
</script>

<template>
  <section class="box" aria-labelledby="sf-h">
    <header class="box-header head">
      <h3 id="sf-h" class="h">Findings</h3>
      <select v-model="state" class="input" aria-label="Which findings">
        <option value="open">Open</option>
        <option value="confirmed">Confirmed</option>
        <option value="dismissed">Dismissed</option>
        <option value="resolved">Resolved</option>
        <option value="">All</option>
      </select>
    </header>
    <p v-if="withheld" class="small secondary pad">
      <Icon name="lock" /> Works-council mode: evidence is shown when you open a finding, and opening it is recorded in the audit log.
    </p>
    <p v-if="error || openError" class="text-danger pad" role="alert">{{ error || openError }}</p>
    <ErrorState v-if="findings.error" :error="findings.error" />
    <Loading v-else-if="findings.loading" />
    <p v-else-if="!findings.items.length" class="box-empty">No {{ state || "" }} findings.</p>
    <ul v-else class="list">
      <li v-for="f in findings.items" :key="f.id" class="box-row finding">
        <Icon name="alert" :class="severityClass(f.severity)" />
        <div class="grow stack-tight">
          <p>
            <strong>{{ title(f) }}</strong>
            <span class="tag tag-outline small here" :class="severityClass(f.severity)">{{ f.severity }}</span>
            <span v-if="f.mode === 'enforce'" class="tag tag-outline small here">{{ responses[f.response] ?? f.response }}</span>
          </p>
          <p class="small secondary">
            <template v-if="f.actor">
              <button type="button" class="link-button" @click="emit('person', f.actor)">{{ f.actor }}</button><template v-if="f.actor_kind !== 'user'"> ({{ f.actor_kind }})</template>
            </template>
            <template v-else-if="f.source_ip">From <span class="mono">{{ f.source_ip }}</span></template>
            · {{ plural(f.count, "signal") }}, <RelTime :at="f.first_at" /> to <RelTime :at="f.last_at" /><template v-if="f.org"> · {{ f.org }}</template>
          </p>
          <p v-if="f.state !== 'open'" class="small secondary">
            {{ f.state }}<template v-if="f.decided_by"> by {{ f.decided_by }}</template><template v-if="f.decided_at">, <RelTime :at="f.decided_at" /></template><template v-if="f.note">: {{ f.note }}</template>
          </p>
          <div v-if="opened.has(f.id)" class="evidence small">
            <p v-for="line in summaryLines(opened.get(f.id)!)" :key="line">{{ line }}</p>
            <p class="secondary">{{ plural(opened.get(f.id)!.evidence.signals.length, "signal") }} kept as evidence: {{ opened.get(f.id)!.evidence.signals.slice(0, 12).join(", ") }}<template v-if="opened.get(f.id)!.evidence.signals.length > 12">…</template></p>
          </div>
          <div v-if="deciding === f.id" class="field-row">
            <input v-model="note" class="input grow" maxlength="4096" placeholder="A note, for the record" aria-label="Note" />
            <button type="button" class="btn btn-small" :disabled="busy" @click="run(f, 'dismiss')">False alarm</button>
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="run(f, 'confirm')">Confirm</button>
            <button type="button" class="btn btn-small" :disabled="busy" @click="run(f, 'resolve')">Resolved</button>
            <button type="button" class="btn btn-small" @click="deciding = ''">Cancel</button>
          </div>
        </div>
        <div class="field-row">
          <button type="button" class="btn btn-small" :aria-expanded="opened.has(f.id)" @click="open(f)">{{ opened.has(f.id) ? "Close" : "Evidence" }}</button>
          <button v-if="canWrite && f.state !== 'dismissed' && f.state !== 'resolved' && deciding !== f.id" type="button" class="btn btn-small" @click="deciding = f.id">Decide</button>
        </div>
      </li>
    </ul>
    <LoadMore v-if="findings.next" :loading="findings.loadingMore" @more="findings.more()" />
  </section>
</template>

<style scoped>
.head {
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4) 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.finding {
  align-items: flex-start;
}

.finding p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.stack-tight {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
}

.here {
  margin-left: var(--space-2);
}

.text-attention {
  color: var(--color-attention-text);
}

.evidence {
  padding: var(--space-2) var(--space-3);
  border-left: 2px solid var(--color-border-default);
}

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}
</style>
