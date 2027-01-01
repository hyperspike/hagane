<script setup lang="ts">
// Your settings › Sessions: where you're signed in, and signing out one of
// them or every other one; the devices hags signed in in a browser; and the
// OAuth apps you let sign you in.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { session, signOut } from "@/lib/session";
import { describeUserAgent } from "@/lib/useragent";

const round = ref(0);
const sessions = useLoad(() => `${session.user?.login}#sessions#${round.value}`, () => call(api.GET("/user/sessions")));
const devices = useLoad(() => `${session.user?.login}#devices#${round.value}`, () => call(api.GET("/user/devices")));
const liveDevices = computed(() => devices.data?.items.filter((d) => d.state === "signed_in") ?? []);
const apps = useLoad(() => `${session.user?.login}#oauth-grants#${round.value}`, () => call(api.GET("/user/oauth-grants")));
const revokeApp = (id: string) => run(() => done(api.DELETE("/user/oauth-grants/{client_id}", { params: { path: { client_id: id } } })));
const revokeDevice = (id: string) => run(() => done(api.DELETE("/user/devices/{device_id}", { params: { path: { device_id: id } } })));
const others = computed(() => sessions.data?.items.filter((s) => !s.current).length ?? 0);
/** The session about to be signed out, or "others". */
const confirming = ref("");
const busy = ref(false);
const error = ref("");
async function run(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    confirming.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const revoke = (id: string) => run(() => done(api.DELETE("/user/sessions/{session_id}", { params: { path: { session_id: id } } })));
const revokeOthers = () => run(() => done(api.DELETE("/user/sessions")));
</script>

<template>
  <div class="stack">
    <h2 class="title">Sessions</h2>
    <p class="secondary intro">
      Where you're signed in. If you don't know one, sign it out, then look at your <RouterLink :to="{ name: 'user-tokens' }">API tokens</RouterLink> and
      <RouterLink :to="{ name: 'user-keys' }">keys</RouterLink>: signing out leaves those working.
    </p>
    <section class="box" aria-labelledby="us-h">
      <header class="box-header head">
        <h3 id="us-h" class="h">Signed in</h3>
        <template v-if="others">
          <button v-if="confirming !== 'others'" type="button" class="btn btn-small" @click="confirming = 'others'">Sign out everywhere else</button>
          <span v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="revokeOthers">Sign out {{ others }} other{{ others === 1 ? "" : "s" }}</button>
            <button type="button" class="btn btn-small" @click="confirming = ''">Cancel</button>
          </span>
        </template>
      </header>
      <p v-if="error" class="text-danger pad" role="alert">{{ error }}</p>
      <ErrorState v-if="sessions.error" :error="sessions.error" />
      <Loading v-else-if="!sessions.data" />
      <ul v-else class="list">
        <li v-for="s in sessions.data.items" :key="s.id" class="box-row row">
          <Icon name="globe" class="muted" />
          <div class="grow">
            <p>
              <strong :title="s.user_agent || undefined">{{ describeUserAgent(s.user_agent) }}</strong>
              <span v-if="s.current" class="tag tag-outline here">This browser</span>
            </p>
            <p class="small secondary">
              <template v-if="s.source_ip">Signed in from <span class="mono">{{ s.source_ip }}</span></template>
              <template v-else>Signed in</template>
              <template v-if="s.provider"> with {{ s.provider }}</template>
              <template v-if="s.source_ip || s.provider">,</template> <RelTime :at="s.created_at" />
            </p>
            <p class="small secondary">
              Last used <RelTime :at="s.last_used_at" /><template v-if="s.ends_at"> · Ends <RelTime :at="s.ends_at" /> if it isn't used</template>
            </p>
          </div>
          <button v-if="s.current" type="button" class="btn btn-small" :disabled="busy" @click="signOut">Sign out</button>
          <button
            v-else-if="confirming !== s.id"
            type="button"
            class="btn btn-small"
            :aria-label="`Sign out ${describeUserAgent(s.user_agent)}${s.source_ip ? `, ${s.source_ip}` : ''}`"
            @click="confirming = s.id"
          >
            Sign out
          </button>
          <span v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="revoke(s.id)">Sign it out</button>
            <button type="button" class="btn btn-small" @click="confirming = ''">Cancel</button>
          </span>
        </li>
      </ul>
    </section>
    <section class="box" aria-labelledby="ud-h">
      <header class="box-header head">
        <h3 id="ud-h" class="h">Devices</h3>
      </header>
      <p class="small secondary pad">
        Where <span class="mono">hags auth login</span> signed in in a browser. Each device renews its own token while it's used, so they aren't in your API tokens.
      </p>
      <ErrorState v-if="devices.error" :error="devices.error" />
      <Loading v-else-if="!devices.data" />
      <p v-else-if="!liveDevices.length" class="small secondary pad">No device is signed in.</p>
      <ul v-else class="list">
        <li v-for="d in liveDevices" :key="d.id" class="box-row row">
          <Icon name="code" class="muted" />
          <div class="grow">
            <p><strong>{{ d.device_name || "A device with no name" }}</strong> <span class="small secondary">({{ d.client }})</span></p>
            <p class="small secondary">
              Signed in<template v-if="d.source_ip"> from <span class="mono">{{ d.source_ip }}</span></template>, <RelTime :at="d.signed_in_at" />
            </p>
            <p class="small secondary">
              <template v-if="d.last_used_at">Last used <RelTime :at="d.last_used_at" /></template><template v-else>Not used yet</template>
              <template v-if="d.expires_at"> · Signed out <RelTime :at="d.expires_at" /> unless it renews</template>
            </p>
          </div>
          <button
            v-if="confirming !== d.id"
            type="button"
            class="btn btn-small"
            :aria-label="`Sign out ${d.device_name || 'the device'}`"
            @click="confirming = d.id"
          >
            Sign out
          </button>
          <span v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="revokeDevice(d.id)">Sign it out</button>
            <button type="button" class="btn btn-small" @click="confirming = ''">Cancel</button>
          </span>
        </li>
      </ul>
    </section>
    <section class="box" aria-labelledby="ua-h">
      <header class="box-header head">
        <h3 id="ua-h" class="h">Apps</h3>
      </header>
      <p class="small secondary pad">The apps you let sign you in, such as Argo CD. Turning one away signs it out and asks you again next time.</p>
      <ErrorState v-if="apps.error" :error="apps.error" />
      <Loading v-else-if="!apps.data" />
      <p v-else-if="!apps.data.items.length" class="small secondary pad">You haven't let an app in.</p>
      <ul v-else class="list">
        <li v-for="a in apps.data.items" :key="a.client_id" class="box-row row">
          <Icon name="globe" class="muted" />
          <div class="grow">
            <p>
              <strong>{{ a.name }}</strong>
              <span class="small secondary"> ({{ a.owner.kind === "org" ? `the organization ${a.owner.login}` : "your enterprise" }})</span>
            </p>
            <p class="small secondary">Let in <RelTime :at="a.granted_at" /> · {{ a.scopes.join(", ") }}</p>
            <p v-if="a.last_used_at" class="small secondary">Last used <RelTime :at="a.last_used_at" /></p>
          </div>
          <button v-if="confirming !== a.client_id" type="button" class="btn btn-small" :aria-label="`Turn ${a.name} away`" @click="confirming = a.client_id">
            Turn away
          </button>
          <span v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="revokeApp(a.client_id)">Turn it away</button>
            <button type="button" class="btn btn-small" @click="confirming = ''">Cancel</button>
          </span>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}

.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  margin: 0;
  padding: var(--space-4);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
  align-items: flex-start;
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.here {
  margin-left: var(--space-2);
}
</style>
