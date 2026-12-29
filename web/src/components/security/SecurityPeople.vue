<script setup lang="ts">
// One member, or agent or bot, as an enterprise's or org's owners see
// them: freeze or thaw them, or one credential, revoke a credential, and
// (unless the enterprise is in works-council mode) what they did and
// where from: anywhere for an enterprise's owners, on the org's
// resources for an org's.
import { computed, ref, watch } from "vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { plural } from "@/lib/format";
import { ApiError, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { activity, cities, describeSignal, places, signalIcon, sparkPath } from "@/lib/security";
import { plural } from "@/lib/format";
import WorldMap from "@/components/security/WorldMap.vue";
import { memberCredentials, memberSightings, memberSignals, revokeCredential, scopeKey, setFrozen, type SecurityScope } from "@/lib/securityCalls";

const props = defineProps<{ scope: SecurityScope; canWrite: boolean; person: string }>();
const emit = defineEmits<{ "update:person": [login: string] }>();

const typed = ref(props.person);
watch(
  () => props.person,
  (p) => (typed.value = p),
);
const login = computed(() => props.person.trim());
const noOne = computed(() => !login.value);
const round = ref(0);
const key = computed(() => (login.value ? `${scopeKey(props.scope)}#${login.value}#${round.value}` : ""));

// With no one looked up, the loaders load nothing.
const creds = useLoad(key, () => (login.value ? memberCredentials(props.scope, login.value) : Promise.resolve(undefined)));
const signals = usePaged(
  () => `${key.value}#signals`,
  (cursor) => (login.value ? memberSignals(props.scope, login.value, cursor) : Promise.resolve({ items: [] })),
);
const sightings = useLoad(
  () => `${key.value}#sightings`,
  () => (noOne.value ? Promise.resolve({ items: [] }) : memberSightings(props.scope, login.value)),
);
const councilMode = computed(
  () => (signals.error instanceof ApiError && signals.error.status === 403) || (sightings.error instanceof ApiError && sightings.error.status === 403),
);
const lines = computed(() => activity(signals.items));
const placeList = computed(() => places(sightings.data?.items ?? []));
const cityList = computed(() => cities(sightings.data?.items ?? []));
// Each credential's places, by provider (the enterprise's owners only:
// sightings carry no org).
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
const total = (hours: readonly number[]) => hours.reduce((a, b) => a + b, 0);

function look() {
  emit("update:person", typed.value.trim());
}

const busy = ref(false);
const error = ref("");
const reason = ref("");
const asking = ref("");
const label = computed(() => (props.scope.kind === "org" ? "in this org" : "in the whole enterprise"));
async function run(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    asking.value = "";
    reason.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const freeze = (credential: string, on: boolean) => run(() => setFrozen(props.scope, login.value, credential, on, reason.value.trim()));
const revoke = (credential: string) => run(() => revokeCredential(props.scope, login.value, credential));
const frozenHere = (c: { frozen: boolean; org_frozen: boolean }) => (props.scope.kind === "org" ? c.org_frozen : c.frozen);
const kinds: Record<string, string> = { session: "Session", token: "Token", ssh_key: "SSH key" };
</script>

<template>
  <section class="box" aria-labelledby="sp-h">
    <header class="box-header head">
      <h3 id="sp-h" class="h">People and agents</h3>
      <form class="field-row" @submit.prevent="look">
        <input v-model="typed" class="input" placeholder="Login" aria-label="Login" autocomplete="off" />
        <button type="submit" class="btn btn-small">Look</button>
      </form>
    </header>
    <p v-if="!login" class="box-empty">Look someone up, or open a finding's person.</p>
    <template v-else>
      <p v-if="error" class="text-danger pad" role="alert">{{ error }}</p>
      <ErrorState v-if="creds.error" :error="creds.error" />
      <Loading v-else-if="!creds.data" />
      <template v-else>
        <div class="box-row who">
          <Icon :name="frozenHere(creds.data) ? 'stop' : 'person'" :class="frozenHere(creds.data) ? 'text-danger' : 'muted'" />
          <div class="grow">
            <p><strong>{{ creds.data.login }}</strong></p>
            <p v-if="creds.data.frozen" class="small text-danger">
              Frozen in the whole enterprise<template v-if="creds.data.frozen_at">, <RelTime :at="creds.data.frozen_at" /></template><template v-if="creds.data.frozen_reason">: {{ creds.data.frozen_reason }}</template>
            </p>
            <p v-else-if="creds.data.org_frozen" class="small text-danger">Frozen in this org<template v-if="creds.data.frozen_reason">: {{ creds.data.frozen_reason }}</template></p>
            <p v-else class="small secondary">Not frozen</p>
          </div>
          <template v-if="canWrite">
            <button v-if="frozenHere(creds.data)" type="button" class="btn btn-small" :disabled="busy" @click="freeze('', false)">Thaw</button>
            <button v-else-if="asking !== 'member'" type="button" class="btn btn-small btn-danger" @click="asking = 'member'">Freeze…</button>
          </template>
        </div>
        <form v-if="asking === 'member'" class="box-row field-row" @submit.prevent="freeze('', true)">
          <input v-model="reason" class="input grow" maxlength="1024" placeholder="Why: they'll see this on their security page" aria-label="Reason" />
          <button type="submit" class="btn btn-small btn-danger" :disabled="busy">Freeze {{ label }}</button>
          <button type="button" class="btn btn-small" @click="asking = ''">Cancel</button>
        </form>

        <h4 class="sub">Credentials</h4>
        <p v-if="!creds.data.items.length" class="box-empty">No sessions, tokens or keys.</p>
        <ul v-else class="list">
          <li v-for="c in creds.data.items" :key="c.id" class="box-row">
            <Icon name="key" :class="frozenHere(c) ? 'text-danger' : 'muted'" />
            <div class="grow">
              <p>{{ kinds[c.kind] ?? c.kind }}<template v-if="c.name"> · {{ c.name }}</template><span v-if="frozenHere(c)" class="tag tag-outline small here text-danger">frozen</span></p>
              <p class="small secondary">
                Made <RelTime :at="c.created_at" /><template v-if="c.last_used_at"> · last used <RelTime :at="c.last_used_at" /></template><template v-if="c.expires_at"> · expires <RelTime :at="c.expires_at" /></template><template v-if="placesOf.get(c.id)?.length"> · from {{ placesOf.get(c.id)!.join(", ") }}</template><template v-if="c.frozen_reason"> · {{ c.frozen_reason }}</template>
              </p>
            </div>
            <svg
              v-if="c.hours"
              class="spark"
              width="90"
              height="22"
              viewBox="0 0 90 22"
              role="img"
              :aria-label="`Used in ${plural(total(c.hours), 'hour')} over the last ${c.hours.length} days`"
            >
              <title>{{ plural(total(c.hours), "hour") }} in {{ c.hours.length }} days</title>
              <path :d="sparkPath(c.hours, 90, 22)" fill="none" stroke="currentColor" stroke-width="1.5" />
            </svg>
            <div v-if="canWrite" class="field-row">
              <template v-if="asking !== c.id">
                <button v-if="frozenHere(c)" type="button" class="btn btn-small" :disabled="busy" @click="freeze(c.id, false)">Thaw</button>
                <button v-else type="button" class="btn btn-small" :disabled="busy" @click="freeze(c.id, true)">Freeze</button>
                <button type="button" class="btn btn-small btn-danger" @click="asking = c.id">Revoke</button>
              </template>
              <template v-else>
                <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="revoke(c.id)">{{ c.kind === "session" ? "Sign it out" : "Revoke it" }}</button>
                <button type="button" class="btn btn-small" @click="asking = ''">Cancel</button>
              </template>
            </div>
          </li>
        </ul>

        <template v-if="!councilMode">
          <h4 class="sub">Where from<template v-if="scope.kind === 'org'"> on this org's resources</template></h4>
          <ErrorState v-if="sightings.error" :error="sightings.error" />
          <Loading v-else-if="!sightings.data" />
          <p v-else-if="!placeList.length" class="box-empty">No sightings.</p>
          <template v-else>
            <div v-if="cityList.length" class="pad"><WorldMap :cities="cityList" /></div>
            <ul class="places" aria-label="Places">
              <li v-for="p in placeList" :key="p.key" class="box place">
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
              </li>
            </ul>
          </template>
        </template>

        <h4 class="sub">Activity<template v-if="scope.kind === 'org'"> in this org</template></h4>
        <p v-if="councilMode" class="box-empty"><Icon name="lock" /> Works-council mode: people's activity isn't shown to owners. Their findings are.</p>
        <ErrorState v-else-if="signals.error" :error="signals.error" />
        <Loading v-else-if="signals.loading" />
        <p v-else-if="!lines.length" class="box-empty">Nothing in the signal retention.</p>
        <ol v-else class="list">
          <li v-for="a in lines" :key="a.key" class="box-row">
            <Icon :name="signalIcon(a.first)" :class="a.first.outcome === 'refused' ? 'text-danger' : 'muted'" />
            <div class="grow">
              <p>{{ describeSignal(a.first) }}<span v-if="a.count > 1" class="counter here">×{{ a.count }}</span></p>
              <p class="small secondary">
                <RelTime :at="a.first.at" /><template v-if="a.first.source_ip"> · <span class="mono">{{ a.first.source_ip }}</span></template><template v-if="a.first.user_agent"> · {{ a.first.user_agent }}</template>
              </p>
            </div>
          </li>
        </ol>
        <LoadMore v-if="signals.next" :loading="signals.loadingMore" @more="signals.more()" />
      </template>
    </template>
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

.sub {
  margin: 0;
  padding: var(--space-3) var(--space-4) var(--space-1);
  font-size: var(--font-size-small);
  color: var(--color-text-secondary);
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4) 0;
}

.list,
.places {
  list-style: none;
  margin: 0;
  padding: 0;
}

.places {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.place {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  margin: 0;
  padding: var(--space-3) var(--space-4);
}

.place p {
  margin: 0;
}

.place-name {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  flex-wrap: wrap;
}

.box-row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.here {
  margin-left: var(--space-2);
}

.spark {
  flex: none;
  color: var(--color-text-muted);
  align-self: center;
}
</style>
