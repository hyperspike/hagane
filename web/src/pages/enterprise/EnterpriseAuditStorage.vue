<script setup lang="ts">
// Enterprise settings › Audit storage: whether the hash chain verifies,
// how long records are kept, the anchors in object storage, and the
// streams that deliver records to a SIEM.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import type { AuditStream } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";

const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.audit.write"));
const path = computed(() => ({ enterprise: slug.value }));
const n = (x: number) => x.toLocaleString("en");

// Verification.
type Verification = Awaited<ReturnType<typeof runVerify>>;
const runVerify = () => call(api.GET("/enterprises/{enterprise}/audit-log/verify", { params: { path: path.value } }));
const verifying = ref(false);
const verification = ref<Verification | null>(null);
const verifyError = ref("");
async function verify() {
  verifying.value = true;
  verifyError.value = "";
  try {
    verification.value = await runVerify();
  } catch (e) {
    verifyError.value = failure(e);
  } finally {
    verifying.value = false;
  }
}

// Retention.
const settingsRound = ref(0);
const settings = useLoad(
  () => `${slug.value}#${settingsRound.value}`,
  () => call(api.GET("/enterprises/{enterprise}/audit-log/settings", { params: { path: path.value } })),
);
const keepForever = ref(true);
const days = ref(365);
const editingRetention = ref(false);
const retentionError = ref("");
function editRetention() {
  keepForever.value = settings.data?.retention_days == null;
  days.value = settings.data?.retention_days ?? 365;
  retentionError.value = "";
  editingRetention.value = true;
}
async function saveRetention() {
  retentionError.value = "";
  try {
    settings.data = await call(api.PUT("/enterprises/{enterprise}/audit-log/settings", { params: { path: path.value }, body: { retention_days: keepForever.value ? null : days.value } }));
    editingRetention.value = false;
  } catch (e) {
    retentionError.value = failure(e);
  }
}

// Anchors.
const anchors = usePaged(
  () => slug.value,
  (cursor) => call(api.GET("/enterprises/{enterprise}/audit-log/anchors", { params: { path: path.value, query: { limit: 10, ...(cursor ? { cursor } : {}) } } })),
);

// Streams.
const streamsRound = ref(0);
const streams = useLoad(
  () => `${slug.value}#${streamsRound.value}`,
  () => call(api.GET("/enterprises/{enterprise}/audit-log/streams", { params: { path: path.value } })),
);
const kinds = { https: "HTTPS (signed JSON lines)", splunk_hec: "Splunk HEC" } as const;
type StreamClass = AuditStream["classes"][number];
const classes: Record<StreamClass, string> = {
  audit: "Audit log",
  "git.access": "Clones and fetches",
  "git.refused": "Refused git access",
  "lfs.download": "LFS downloads",
  "registry.pull": "Registry pulls",
  "archive.download": "Archive and release downloads",
  "api.refused": "Refused API requests",
  "credential.use": "Sign-ins from new places",
  "auth.grant": "Outside agents' token requests",
  "security.finding": "Security findings",
};
const blank = () => ({
  name: "",
  kind: "https" as keyof typeof kinds,
  url: "https://",
  secret: "",
  enabled: true,
  backfill: false,
  classes: ["audit"] as StreamClass[],
});
const adding = ref(false);
const nf = reactive(blank());
const streamError = ref("");
const busy = ref("");
async function addStream() {
  streamError.value = "";
  busy.value = "new";
  try {
    await call(api.POST("/enterprises/{enterprise}/audit-log/streams", { params: { path: path.value }, body: { ...nf } }));
    Object.assign(nf, blank());
    adding.value = false;
    streamsRound.value++;
  } catch (e) {
    streamError.value = failure(e);
  } finally {
    busy.value = "";
  }
}
const sp = (s: AuditStream) => ({ params: { path: { ...path.value, stream_id: s.id } } });
async function toggle(s: AuditStream) {
  streamError.value = "";
  busy.value = s.id;
  try {
    await call(api.PATCH("/enterprises/{enterprise}/audit-log/streams/{stream_id}", { ...sp(s), body: { enabled: !s.enabled } }));
    streamsRound.value++;
  } catch (e) {
    streamError.value = failure(e);
  } finally {
    busy.value = "";
  }
}
const rotating = ref("");
const newSecret = ref("");
async function rotate(s: AuditStream) {
  streamError.value = "";
  busy.value = s.id;
  try {
    await call(api.PATCH("/enterprises/{enterprise}/audit-log/streams/{stream_id}", { ...sp(s), body: { secret: newSecret.value } }));
    rotating.value = "";
    newSecret.value = "";
    streamsRound.value++;
  } catch (e) {
    streamError.value = failure(e);
  } finally {
    busy.value = "";
  }
}
async function remove(s: AuditStream) {
  if (!confirm(`Stop and remove the stream ${s.name}?`)) return;
  streamError.value = "";
  busy.value = s.id;
  try {
    await done(api.DELETE("/enterprises/{enterprise}/audit-log/streams/{stream_id}", sp(s)));
    streamsRound.value++;
  } catch (e) {
    streamError.value = failure(e);
  } finally {
    busy.value = "";
  }
}
const behind = (s: AuditStream) => Math.max(0, (settings.data?.head_seq ?? 0) - s.delivered_seq);
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Audit storage</h2>
      <p class="secondary small intro">
        Each record carries the hash of the one before it, so a record changed, removed or slipped in breaks the chain. Anchors in object storage
        and copies in a SIEM show it wasn't rewritten.
      </p>
    </div>

    <section class="box" aria-labelledby="as-ver-h">
      <h3 id="as-ver-h" class="box-header hh">Integrity</h3>
      <div class="pad stack-sm">
        <p v-if="!verification" class="small secondary">Recompute every kept record's hash and check each links to the one before.</p>
        <p v-else-if="verification.verified" class="small" role="status">
          <Icon name="check" class="text-success" /> <strong>The chain verifies.</strong> {{ n(verification.checked) }} records checked, #{{ n(verification.first_seq) }} to
          #{{ n(verification.last_seq) }}<template v-if="verification.anchors_checked">, {{ n(verification.anchors_checked) }} against their anchors</template>. Last hash
          <span class="mono">{{ verification.last_hash }}</span>
        </p>
        <p v-else class="small text-danger" role="alert">
          <Icon name="alert" /> <strong>The chain is broken at record #{{ n(verification.broken_at ?? 0) }}.</strong> {{ n(verification.checked) }} records checked from
          #{{ n(verification.first_seq) }}. Something changed, removed or inserted a record there.
        </p>
        <p><button type="button" class="btn" :disabled="verifying" @click="verify"><Icon name="shield" />{{ verifying ? "Verifying…" : verification ? "Verify again" : "Verify" }}</button></p>
        <p v-if="verifyError" class="text-danger" role="alert">{{ verifyError }}</p>
      </div>
    </section>

    <section class="box" aria-labelledby="as-ret-h">
      <h3 id="as-ret-h" class="box-header hh">Retention</h3>
      <ErrorState v-if="settings.error" :error="settings.error" />
      <Loading v-else-if="!settings.data" />
      <div v-else class="pad stack-sm">
        <dl class="facts small">
          <dt>Kept</dt>
          <dd>{{ settings.data.retention_days == null ? "Forever" : `${n(settings.data.retention_days)} days` }}</dd>
          <dt>Records</dt>
          <dd>through #{{ n(settings.data.head_seq) }}<template v-if="settings.data.pruned_through">; #{{ n(settings.data.pruned_through) }} and earlier removed</template></dd>
          <dt>Anchored</dt>
          <dd>
            <template v-if="settings.data.anchored_seq">through #{{ n(settings.data.anchored_seq) }}<template v-if="settings.data.anchored_at">, <RelTime :at="settings.data.anchored_at" /></template></template>
            <template v-else>Nothing yet</template>
          </dd>
        </dl>
        <p class="small secondary">Old records are removed only once anchored and delivered to every enabled stream.</p>
        <template v-if="write">
          <p v-if="!editingRetention"><button type="button" class="btn btn-small" @click="editRetention"><Icon name="pencil" />Change</button></p>
          <form v-else class="stack-sm" aria-label="Retention" @submit.prevent="saveRetention">
            <label class="choice"><input v-model="keepForever" type="radio" name="as-keep" :value="true" /> Keep every record</label>
            <label class="choice">
              <input v-model="keepForever" type="radio" name="as-keep" :value="false" /> Remove records older than
              <input v-model.number="days" type="number" min="30" max="36500" class="input days" aria-label="Days" :disabled="keepForever" /> days
            </label>
            <div class="field-row">
              <button type="submit" class="btn btn-primary">Save</button>
              <button type="button" class="btn" @click="editingRetention = false">Cancel</button>
            </div>
            <p v-if="retentionError" class="text-danger" role="alert">{{ retentionError }}</p>
          </form>
        </template>
      </div>
    </section>

    <section class="box" aria-labelledby="as-str-h">
      <div class="box-header bar">
        <h3 id="as-str-h" class="hh">Streams</h3>
        <button v-if="write && !adding" type="button" class="btn btn-small" @click="adding = true"><Icon name="plus" />Add a stream</button>
      </div>
      <form v-if="adding" class="pad stack-sm add" aria-label="New stream" @submit.prevent="addStream">
        <div class="two">
          <div class="field">
            <label for="as-name">Name</label>
            <input id="as-name" v-model="nf.name" class="input" required maxlength="100" pattern="[A-Za-z0-9][A-Za-z0-9 ._\-]*" />
          </div>
          <div class="field">
            <label for="as-kind">Kind</label>
            <select id="as-kind" v-model="nf.kind" class="input">
              <option v-for="(l, k) in kinds" :key="k" :value="k">{{ l }}</option>
            </select>
          </div>
        </div>
        <div class="field">
          <label for="as-url">URL</label>
          <input id="as-url" v-model="nf.url" type="url" class="input mono" required pattern="https://.*" maxlength="2048" />
        </div>
        <div class="field">
          <label for="as-secret">{{ nf.kind === "splunk_hec" ? "HEC token" : "Signing secret" }}</label>
          <input id="as-secret" v-model="nf.secret" type="password" class="input mono" required minlength="16" maxlength="512" autocomplete="new-password" />
          <p class="help small secondary">
            <template v-if="nf.kind === 'https'">Batches are signed with HMAC-SHA256 of the body: <span class="mono">X-Hagane-Signature: sha256=…</span>.</template>
            <template v-else>Sent as <span class="mono">Authorization: Splunk …</span>.</template>
            Kept in the secret store and never shown again.
          </p>
        </div>
        <label class="choice"><input v-model="nf.enabled" type="checkbox" /> Deliver now</label>
        <label class="choice"><input v-model="nf.backfill" type="checkbox" /> Also deliver every audit record already kept</label>
        <fieldset class="stack-sm">
          <legend>Send</legend>
          <label v-for="(l, c) in classes" :key="c" class="choice"><input v-model="nf.classes" type="checkbox" :value="c" /> {{ l }}</label>
          <p class="small secondary">Security signals go as OCSF events, from now on.</p>
        </fieldset>
        <div class="field-row">
          <button type="submit" class="btn btn-primary" :disabled="busy === 'new'">Add stream</button>
          <button type="button" class="btn" @click="adding = false">Cancel</button>
        </div>
      </form>
      <ErrorState v-if="streams.error" :error="streams.error" />
      <Loading v-else-if="!streams.data" />
      <p v-else-if="!streams.data.items.length && !adding" class="box-empty">No streams. Records stay only here and in the anchors.</p>
      <ul v-else class="list">
        <li v-for="s in streams.data.items" :key="s.id" class="row stream">
          <div class="grow">
            <p>
              <strong>{{ s.name }}</strong>{{ " " }}<span class="tag tag-outline">{{ kinds[s.kind] }}</span
              >{{ " " }}<span v-if="!s.enabled" class="tag tag-outline muted">Paused</span>
            </p>
            <p class="small secondary">{{ s.classes.map((c) => classes[c]).join(", ") }}</p>
            <p class="small mono secondary ellipsis">{{ s.url }}</p>
            <p class="small secondary">
              Delivered through #{{ n(s.delivered_seq) }}<template v-if="behind(s)">, {{ n(behind(s)) }} behind</template
              ><template v-if="s.last_success_at">; last <RelTime :at="s.last_success_at" /></template>.
            </p>
            <p v-if="s.last_error" class="small text-danger">Last attempt failed: {{ s.last_error }}</p>
            <form v-if="rotating === s.id" class="field-row rot" :aria-label="`New secret for ${s.name}`" @submit.prevent="rotate(s)">
              <label :for="`as-rot-${s.id}`" class="sr-only">New secret</label>
              <input :id="`as-rot-${s.id}`" v-model="newSecret" type="password" class="input mono" required minlength="16" maxlength="512" autocomplete="new-password" placeholder="New secret" />
              <button type="submit" class="btn btn-small btn-primary" :disabled="busy === s.id">Save</button>
              <button type="button" class="btn btn-small" @click="rotating = ''">Cancel</button>
            </form>
          </div>
          <div v-if="write" class="acts">
            <button type="button" class="btn btn-small" :disabled="busy === s.id" @click="toggle(s)">{{ s.enabled ? "Pause" : "Resume" }}</button>
            <button type="button" class="btn btn-small" :disabled="busy === s.id" @click="(rotating = s.id), (newSecret = '')"><Icon name="key" />New secret</button>
            <button type="button" class="btn btn-small btn-danger" :disabled="busy === s.id" :aria-label="`Remove ${s.name}`" @click="remove(s)"><Icon name="trash" /></button>
          </div>
        </li>
      </ul>
      <p v-if="streamError" class="pad text-danger" role="alert">{{ streamError }}</p>
    </section>

    <section class="box" aria-labelledby="as-anc-h">
      <h3 id="as-anc-h" class="box-header hh">Anchors</h3>
      <ErrorState v-if="anchors.error" :error="anchors.error" />
      <Loading v-else-if="anchors.loading" />
      <p v-else-if="!anchors.items.length" class="box-empty">No anchors yet. They're written when object storage is configured.</p>
      <ul v-else class="list">
        <li v-for="a in anchors.items" :key="a.seq" class="row">
          <div class="grow">
            <p class="small"><strong>#{{ n(a.seq) }}</strong>{{ " " }}<span class="secondary"><RelTime :at="a.at" />; locked until <RelTime :at="a.retain_until" /></span></p>
            <p class="small mono secondary ellipsis" :title="a.location">{{ a.location }}</p>
            <p class="small mono ellipsis">{{ a.hash }}</p>
          </div>
        </li>
      </ul>
      <LoadMore v-if="anchors.next" :loading="anchors.loadingMore" @more="anchors.more" />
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
  gap: var(--space-2);
}

.stack-sm p {
  margin: 0;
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

.two {
  display: grid;
  grid-template-columns: 2fr 1fr;
  gap: var(--space-3);
}

.add {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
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

.acts {
  display: flex;
  gap: var(--space-2);
}

.rot {
  margin-top: var(--space-2);
}

.mono {
  word-break: break-all;
}
</style>
