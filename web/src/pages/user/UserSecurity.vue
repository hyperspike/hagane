<script setup lang="ts">
// Your settings › Security (docs/design/security-signals.md §7.1): the page
// for "is anyone else using my account?". Where your credentials were used
// from, each credential's last 30 days, what you did as the forge saw it,
// and what its detector said about you. While you're frozen it opens with
// why, and the appeal.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { activity, alone, cities, countOf, describeSignal, placeKey, places, signalIcon, sparkPath } from "@/lib/security";
import WorldMap from "@/components/security/WorldMap.vue";
import { session } from "@/lib/session";
import { describeUserAgent } from "@/lib/useragent";
import type { IconName } from "@/icons.gen";

type Finding = components["schemas"]["SecurityFinding"];

const round = ref(0);
const key = (what: string) => `${session.user?.login}#security#${what}#${round.value}`;
const me = useLoad(() => key("me"), () => call(api.GET("/user/security")));
const summary = useLoad(() => key("summary"), () => call(api.GET("/user/security/summary")));
const sightings = useLoad(() => key("sightings"), () => call(api.GET("/user/sightings", { params: { query: { limit: 100 } } })));
const tokens = useLoad(() => key("tokens"), () => call(api.GET("/user/tokens")));
const sessions = useLoad(() => key("sessions"), () => call(api.GET("/user/sessions")));
const sshKeys = useLoad(() => key("ssh-keys"), () => call(api.GET("/user/ssh-keys")));
const signingKeys = useLoad(() => key("signing-keys"), () => call(api.GET("/user/signing-keys")));
const findings = usePaged(
  () => key("findings"),
  (cursor) => call(api.GET("/user/security/findings", { params: { query: { limit: 20, ...(cursor ? { cursor } : {}) } } })),
);

// The trust boundary's refusals (§6) say what the run read and where it
// tried to write; each has the approval that lets that one call through.
function boundary(f: Finding): { text: string; approval: string } | null {
  const s = (f.evidence?.summary ?? {}) as Record<string, unknown>;
  const str = (k: string) => (typeof s[k] === "string" ? (s[k] as string) : "");
  const refused = f.response === "refused";
  if (f.rule === "agent-trust-boundary") {
    const read = Array.isArray(s.private) ? (s.private as string[]).join(", ") : "";
    return {
      text: `After reading ${str("untrusted") || "untrusted content"}${read ? ` and ${read}` : ""}, it ${refused ? "was refused" : "wrote"} ${str("operation")} on ${str("target")}.`,
      approval: str("approval_id"),
    };
  }
  if (f.rule === "agent-fan-out") {
    return { text: `It reached for ${str("target")} after ${String(s.repos ?? "many")} repos; ${str("operation")} was ${refused ? "refused" : "let through"}.`, approval: str("approval_id") };
  }
  return null;
}

// --- the header ---

const counts = computed(() => summary.data?.counts ?? []);
const numbers = computed(() => [
  { label: "places", value: places(sightings.data?.items ?? []).length, hint: "Networks and providers your credentials were used from" },
  { label: "clones and fetches", value: countOf(counts.value, "git.access", "allowed"), hint: "In the last 30 days, yours and your agents'" },
  {
    label: "refusals",
    value: countOf(counts.value, ["api.refused", "git.refused"], "refused"),
    hint: "Requests the forge refused you in the last 30 days",
  },
  { label: "open findings", value: findings.items.filter((f) => f.state === "open").length, hint: "What the detector raised about you" },
]);

// --- places ---

const placeList = computed(() => places(sightings.data?.items ?? []));
const lonely = computed(() => alone(sightings.data?.items ?? []));
const cityList = computed(() => cities(sightings.data?.items ?? []));
const lonelyPlaces = computed(() => new Set([...lonely.value.values()].flat()));

// --- credentials ---

interface Row {
  id: string;
  kind: "token" | "session" | "ssh_key" | "signing_key";
  name: string;
  detail: string;
  lastUsed?: string | null | undefined;
  current: boolean;
  hours: number[];
  places: string[];
}
const hoursOf = computed(() => new Map((summary.data?.credentials ?? []).map((c) => [c.credential_id, c.hours])));
const placesOf = computed(() => {
  const by = new Map<string, string[]>();
  for (const s of sightings.data?.items ?? []) {
    const name = s.asn_name || (s.asn ? `AS${s.asn}` : s.network);
    const list = by.get(s.credential_id) ?? [];
    if (!list.includes(name)) list.push(name);
    by.set(s.credential_id, list);
  }
  return by;
});
const empty = computed(() => new Array(summary.data?.days ?? 30).fill(0));
const rows = computed<Row[]>(() => {
  const out: Row[] = [];
  for (const s of sessions.data?.items ?? []) {
    out.push({
      id: s.id,
      kind: "session",
      name: describeUserAgent(s.user_agent),
      detail: s.provider ? `Signed in with ${s.provider}` : "Signed in",
      lastUsed: s.last_used_at,
      current: s.current,
      hours: hoursOf.value.get(s.id) ?? empty.value,
      places: placesOf.value.get(s.id) ?? [],
    });
  }
  for (const t of tokens.data?.items ?? []) {
    if (t.revoked) continue;
    out.push({
      id: t.id,
      kind: "token",
      name: t.name,
      detail: t.permissions ? `Narrowed to ${t.permissions.join(", ")}` : "Everything you may do",
      lastUsed: t.last_used_at,
      current: false,
      hours: hoursOf.value.get(t.id) ?? empty.value,
      places: placesOf.value.get(t.id) ?? [],
    });
  }
  // An SSH key is sighted where git saw it fetch or push from.
  for (const k of sshKeys.data?.items ?? []) {
    out.push({
      id: k.id,
      kind: "ssh_key",
      name: k.title || k.fingerprint,
      detail: `SSH key ${k.fingerprint}`,
      lastUsed: k.last_used_at,
      current: false,
      hours: hoursOf.value.get(k.id) ?? empty.value,
      places: placesOf.value.get(k.id) ?? [],
    });
  }
  // A signing key signs on your own machine; the forge only sees the
  // commits, pushed with some other credential of yours, so it has no
  // places of its own.
  for (const k of signingKeys.data?.items ?? []) {
    out.push({
      id: k.id,
      kind: "signing_key",
      name: k.title || k.fingerprint,
      detail: `${k.kind === "gpg" ? "OpenPGP" : "SSH"} signing key · signs on your machine, so it has no places of its own`,
      lastUsed: null,
      current: false,
      hours: [],
      places: [],
    });
  }
  return out;
});
const icons: Record<Row["kind"], IconName> = { token: "key", session: "globe", ssh_key: "shield-lock", signing_key: "git-commit" };
const total = (hours: number[]) => hours.reduce((a, b) => a + b, 0);

const confirming = ref("");
const busy = ref(false);
const error = ref("");
async function revoke(r: Row) {
  busy.value = true;
  error.value = "";
  try {
    if (r.kind === "token") await done(api.DELETE("/user/tokens/{token_id}", { params: { path: { token_id: r.id } } }));
    else if (r.kind === "ssh_key") await done(api.DELETE("/user/ssh-keys/{key_id}", { params: { path: { key_id: r.id } } }));
    else if (r.kind === "signing_key") await done(api.DELETE("/user/signing-keys/{key_id}", { params: { path: { key_id: r.id } } }));
    else await done(api.DELETE("/user/sessions/{session_id}", { params: { path: { session_id: r.id } } }));
    confirming.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

// --- activity ---

const filters = [
  { id: "", label: "Everything" },
  { id: "git.access,lfs.download,registry.pull,archive.download", label: "Reads" },
  { id: "credential.use", label: "Sign-ins and new places" },
  { id: "refused", label: "Refusals" },
] as const;
const filter = ref<string>("");
const agents = ref(false);
const signals = usePaged(
  () => `${key("signals")}#${filter.value}#${agents.value}`,
  (cursor) =>
    call(
      api.GET("/user/security/signals", {
        params: {
          query: {
            limit: 50,
            agents: agents.value,
            ...(filter.value === "refused" ? { outcome: "refused" as const } : filter.value ? { class: filter.value } : {}),
            ...(cursor ? { cursor } : {}),
          },
        },
      }),
    ),
);
const lines = computed(() => activity(signals.items));

// --- findings ---

const responses: Record<string, string> = {
  notified: "You and the owners were told",
  froze_credential: "A credential was frozen",
  froze_principal: "Your account was frozen",
  revoked_ssf_token: "The Shared Signals token you pushed was revoked",
  throttled: "Your rate limits were cut for a while",
  refused: "The call was refused, and you were told",
};
const states: Record<string, string> = {
  open: "Open",
  dismissed: "Dismissed: a false alarm",
  confirmed: "Confirmed",
  resolved: "Resolved",
};
const findingTitle = (f: Finding) => f.rule_name || f.rule.replaceAll("-", " ").replace(/^./, (c) => c.toUpperCase());

// --- the appeal ---

const appeal = ref("");
const appealing = ref(false);
const appealError = ref("");
async function sendAppeal() {
  appealing.value = true;
  appealError.value = "";
  try {
    await done(api.POST("/user/security/appeal", { body: { message: appeal.value } }));
    appeal.value = "";
    round.value++;
  } catch (e) {
    appealError.value = failure(e);
  } finally {
    appealing.value = false;
  }
}
const appealed = computed(() => me.data?.freezes.some((f) => f.appealed) ?? false);
// Admins who saw Hagane as you (docs/design/impersonation-and-abuse.md):
// who, why, read-only or acting, and until when.
const impersonations = computed(() => (me.data?.notices ?? []).filter((n) => n.reason === "impersonation" && n.impersonation));
</script>

<template>
  <div class="stack">
    <h2 class="title">Security</h2>
    <p class="secondary intro">
      Where your account is used from, and what the forge saw it do. If something here isn't you, revoke it here, then look at your
      <RouterLink :to="{ name: 'user-keys' }">keys</RouterLink>.
    </p>

    <!-- Frozen: why, and the appeal. -->
    <section v-if="me.data?.frozen" class="box frozen" aria-labelledby="sec-frozen" role="alert">
      <header class="box-header"><Icon name="shield-lock" /><h3 id="sec-frozen" class="h">Your account is frozen</h3></header>
      <div class="box-body stack">
        <ul class="plain">
          <li v-for="f in me.data.freezes" :key="`${f.org}#${f.credential_id}#${f.frozen_at}`">
            <strong>{{ f.credential_id ? "A credential" : "You" }}</strong>
            <template v-if="f.org"> in {{ f.org }}</template>
            <template v-else> across the enterprise</template>, since <RelTime :at="f.frozen_at" /><template v-if="f.reason">: {{ f.reason }}</template>
          </li>
        </ul>
        <p class="secondary">Until it's lifted the API and git refuse you; this page still works. If it was you, say so: the owners are told.</p>
        <p v-if="appealed" class="text-success"><Icon name="check" /> You've appealed. The owners have been told.</p>
        <form v-else class="stack" @submit.prevent="sendAppeal">
          <label for="sec-appeal" class="label">Appeal</label>
          <textarea id="sec-appeal" v-model="appeal" class="input" maxlength="4096" required placeholder="What you were doing, and why it was you." />
          <p v-if="appealError" class="text-danger" role="alert">{{ appealError }}</p>
          <div><button type="submit" class="btn btn-primary" :disabled="appealing || !appeal.trim()">Send the appeal</button></div>
        </form>
      </div>
    </section>

    <!-- Impersonated: an admin saw Hagane as you. -->
    <section v-if="impersonations.length" class="box impersonated" aria-labelledby="sec-imp">
      <header class="box-header"><Icon name="eye" /><h3 id="sec-imp" class="h">An admin saw Hagane as you</h3></header>
      <div class="box-body stack">
        <ul class="plain stack">
          <li v-for="n in impersonations" :key="n.id">
            <strong>{{ n.impersonation!.by }}</strong>, {{ n.impersonation!.mode === "act" ? "able to act as you" : "read-only" }},
            <RelTime :at="n.at" /> until <RelTime :at="n.impersonation!.ends_at" />: <q>{{ n.impersonation!.reason }}</q>
          </li>
        </ul>
        <p class="small secondary">
          They never saw your credentials, tokens, keys or these settings, and what they did is in the audit log as theirs. If you didn't expect it, ask your enterprise's
          admins.
        </p>
      </div>
    </section>

    <ErrorState v-if="summary.error && summary.error.status !== 503" :error="summary.error" />
    <p v-else-if="summary.error" class="secondary">This forge records no security signals, so there's nothing to show here.</p>

    <!-- The numbers. -->
    <dl v-if="summary.data" class="numbers">
      <div v-for="n in numbers" :key="n.label" class="number" :title="n.hint">
        <dt class="small secondary">{{ n.label }}</dt>
        <dd>{{ n.value }}</dd>
      </div>
    </dl>

    <!-- Places. -->
    <section v-if="!summary.error" class="stack" aria-labelledby="sec-places">
      <h3 id="sec-places" class="h-section">Where you've been</h3>
      <ErrorState v-if="sightings.error" :error="sightings.error" />
      <Loading v-else-if="!sightings.data" />
      <p v-else-if="!placeList.length" class="box box-empty">Nowhere yet: places show once a credential of yours is used.</p>
      <WorldMap v-if="cityList.length" :cities="cityList" />
      <ul v-if="placeList.length" class="places">
        <li v-for="p in placeList" :key="p.key" class="box place" :class="{ alone: lonelyPlaces.has(p.key) }">
          <p class="place-name">
            <Icon :name="p.tags.length ? 'shield' : 'globe'" class="muted" />
            <strong>{{ p.name }}</strong>
            <span v-for="t in p.tags" :key="t" class="tag tag-outline small">{{ t }}</span>
          </p>
          <p class="small secondary">
            {{ p.networks.length === 1 ? p.networks[0] : plural(p.networks.length, "network") }}<template v-if="p.country"> · {{ p.country }}</template>
          </p>
          <p class="small secondary">First <RelTime :at="p.firstSeen" /> · last <RelTime :at="p.lastSeen" /></p>
          <p class="small secondary">{{ plural(p.credentials.length, "credential") }} · {{ plural(p.seen, "hour") }}</p>
          <p v-if="lonelyPlaces.has(p.key)" class="small text-attention"><Icon name="alert" /> Only one credential was used from here</p>
        </li>
      </ul>
    </section>

    <!-- Credentials. -->
    <section class="box" aria-labelledby="sec-creds">
      <header class="box-header"><h3 id="sec-creds" class="h">Your sessions, tokens and keys</h3></header>
      <p v-if="error" class="text-danger pad" role="alert">{{ error }}</p>
      <ErrorState
        v-if="tokens.error || sessions.error || sshKeys.error || signingKeys.error"
        :error="(tokens.error || sessions.error || sshKeys.error || signingKeys.error)!"
      />
      <Loading v-else-if="!tokens.data || !sessions.data || !sshKeys.data || !signingKeys.data" />
      <p v-else-if="!rows.length" class="box-empty">None.</p>
      <ul v-else class="list">
        <li v-for="r in rows" :key="r.id" class="box-row cred" :class="{ alone: lonely.has(r.id) }">
          <Icon :name="icons[r.kind]" class="muted" />
          <div class="grow">
            <p>
              <strong>{{ r.name }}</strong>
              <span v-if="r.current" class="tag tag-outline here">This browser</span>
              <span v-if="lonely.has(r.id)" class="tag tag-outline here text-attention" :title="`Used from ${lonely.get(r.id)!.join(', ')}, where nothing else of yours was`">
                <Icon name="alert" /> Somewhere only it was
              </span>
            </p>
            <p class="small secondary">
              {{ r.detail }}<template v-if="r.lastUsed"> · last used <RelTime :at="r.lastUsed" /></template>
              <template v-if="r.places.length"> · from {{ r.places.join(", ") }}</template>
            </p>
          </div>
          <svg
            v-if="summary.data && r.kind !== 'signing_key'"
            class="spark"
            width="90"
            height="22"
            viewBox="0 0 90 22"
            role="img"
            :aria-label="`Used in ${plural(total(r.hours), 'hour')} over the last ${summary.data.days} days`"
          >
            <title>{{ plural(total(r.hours), "hour") }} in {{ summary.data.days }} days</title>
            <path :d="sparkPath(r.hours, 90, 22)" fill="none" stroke="currentColor" stroke-width="1.5" />
          </svg>
          <template v-if="!r.current">
            <button v-if="confirming !== r.id" type="button" class="btn btn-small" :aria-label="`Revoke ${r.name}`" @click="confirming = r.id">Revoke</button>
            <span v-else class="field-row">
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="revoke(r)">{{ r.kind === "session" ? "Sign it out" : r.kind === "token" ? "Revoke it" : "Remove it" }}</button>
              <button type="button" class="btn btn-small" @click="confirming = ''">Cancel</button>
            </span>
          </template>
        </li>
      </ul>
    </section>

    <!-- Findings. -->
    <section class="box" aria-labelledby="sec-findings">
      <header class="box-header"><h3 id="sec-findings" class="h">What the detector said about you</h3></header>
      <ErrorState v-if="findings.error" :error="findings.error" />
      <Loading v-else-if="findings.loading" />
      <p v-else-if="!findings.items.length" class="box-empty">Nothing: no rule has matched what you or your agents did.</p>
      <ul v-else class="list">
        <li v-for="f in findings.items" :key="f.id" class="box-row finding">
          <Icon :name="f.state === 'open' ? 'alert' : 'check'" :class="f.state === 'open' ? 'text-attention' : 'muted'" />
          <div class="grow">
            <p>
              <strong>{{ findingTitle(f) }}</strong> <span class="tag tag-outline small">{{ f.severity }}</span>
              <span v-if="f.actor_kind === 'agent'" class="small secondary"> · your agent {{ f.actor }}</span>
            </p>
            <p class="small secondary">
              {{ plural(f.count, "signal") }} from <RelTime :at="f.first_at" /> to <RelTime :at="f.last_at" /><template v-if="f.org"> in {{ f.org }}</template>
              · {{ responses[f.response] ?? f.response }}
            </p>
            <p v-if="boundary(f)" class="small">
              {{ boundary(f)!.text }}
              <RouterLink v-if="boundary(f)!.approval" :to="{ name: 'approval', params: { id: boundary(f)!.approval } }">The refused call's approval</RouterLink>
            </p>
            <p class="small secondary">
              {{ states[f.state] ?? f.state }}<template v-if="f.decided_by"> by {{ f.decided_by }}</template>
              <template v-if="f.decided_at">, <RelTime :at="f.decided_at" /></template><template v-if="f.note">: {{ f.note }}</template>
            </p>
          </div>
        </li>
      </ul>
      <LoadMore v-if="findings.next" :loading="findings.loadingMore" @more="findings.more()" />
    </section>

    <!-- Activity. -->
    <section v-if="!summary.error" class="box" aria-labelledby="sec-activity">
      <header class="box-header act-head">
        <h3 id="sec-activity" class="h">Activity</h3>
        <div class="field-row">
          <label class="choice small"><input v-model="agents" type="checkbox" /> Your agents'</label>
          <select v-model="filter" class="input" aria-label="Show">
            <option v-for="f in filters" :key="f.id" :value="f.id">{{ f.label }}</option>
          </select>
        </div>
      </header>
      <ErrorState v-if="signals.error" :error="signals.error" />
      <Loading v-else-if="signals.loading" />
      <p v-else-if="!lines.length" class="box-empty">Nothing in the signal retention.</p>
      <ol v-else class="list">
        <li v-for="a in lines" :key="a.key" class="box-row">
          <Icon :name="signalIcon(a.first)" :class="a.first.outcome === 'refused' ? 'text-danger' : 'muted'" />
          <div class="grow">
            <p>
              {{ describeSignal(a.first) }}<span v-if="a.count > 1" class="counter here" :title="`${a.count} alike in a row`">×{{ a.count }}</span>
              <span v-if="agents && a.first.actor" class="small secondary"> · {{ a.first.actor }}</span>
            </p>
            <p class="small secondary">
              <RelTime :at="a.first.at" /><template v-if="a.count > 1"> (from <RelTime :at="a.since" />)</template>
              <template v-if="a.first.source_ip"> · <span class="mono">{{ a.first.source_ip }}</span></template>
              <template v-if="a.first.detail.asn_name"> · {{ a.first.detail.asn_name }}</template>
              <template v-if="a.first.user_agent"> · {{ a.first.user_agent }}</template>
            </p>
          </div>
        </li>
      </ol>
      <LoadMore v-if="signals.next" :loading="signals.loadingMore" @more="signals.more()" />
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro,
.row p,
.place p,
.box-row p {
  margin: 0;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  margin: 0;
  padding: var(--space-4);
}

.plain,
.list,
.places {
  list-style: none;
  margin: 0;
  padding: 0;
}

.impersonated {
  border-color: var(--color-attention-text);
}

.frozen {
  border-color: var(--color-danger-text);
}

.frozen .box-header {
  color: var(--color-danger-text);
}

.numbers {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(140px, 1fr));
  gap: var(--space-3);
  margin: 0;
}

.number {
  padding: var(--space-3) var(--space-4);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-box-body);
}

.number dd {
  margin: 0;
  font-size: var(--font-size-h2);
  font-variant-numeric: tabular-nums;
}

.places {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  gap: var(--space-3);
}

.place {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  padding: var(--space-3) var(--space-4);
}

.place-name {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex-wrap: wrap;
}

.alone {
  border-left: 3px solid var(--color-attention-text);
}

.text-attention {
  color: var(--color-attention-text);
}

.cred,
.finding {
  align-items: flex-start;
}

.grow {
  flex: 1;
  min-width: 0;
}

/* A key's fingerprint is one long word: on a phone it wraps, rather than
   widening the page. */
.cred .secondary {
  overflow-wrap: anywhere;
}

.here {
  margin-left: var(--space-2);
}

.spark {
  flex: none;
  color: var(--color-text-muted);
  align-self: center;
}

.cred.alone .spark {
  color: var(--color-attention-text);
}

.act-head {
  justify-content: space-between;
}
</style>
