<script setup lang="ts">
// Hagane's own Shared Signals (docs/design/step-up-ssf-dbsc.md §2, Transmitting): who
// receives the enterprise's CAEP and RISC events, and their streams. A
// receiver is a token for the stream management API; with it the receiver
// makes its own streams, or an owner makes a push stream for it here.
// The other half of IdpSharedSignals.vue, which receives an IdP's.
import { reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import CopyLine from "@/components/CopyLine.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Stream = components["schemas"]["SSFTransmitterStream"];
type Alg = components["schemas"]["SSFSigningAlg"];
// ES384 is for a receiver leaving P-256; both keys are in the JWKS.
const algs: Record<Alg, string> = { ES256: "ES256 (P-256)", ES384: "ES384 (P-384)" };

const props = defineProps<{ enterprise: string; write: boolean }>();
const path = () => ({ params: { path: { enterprise: props.enterprise } } });
const load = () => call(api.GET("/enterprises/{enterprise}/ssf/receivers", path()));
const list = useLoad(() => props.enterprise, load);
const busy = ref(false);
const error = ref("");
const token = ref<{ name: string; token: string } | null>(null);
const form = reactive({ name: "", audience: "", signing_alg: "ES256" as Alg });
// The push stream being made, by receiver.
const pushing = ref("");
const push = reactive({ endpoint_url: "https://", authorization_header: "", include_email: false });

const when = (s?: string) => (s ? new Date(s).toLocaleString() : "never");
const short = (e: string) => e.slice(e.lastIndexOf("/") + 1);
const method = (s: Stream) => (s.delivery_method.endsWith("8936") ? "poll" : "push");
// Who set a stream's status, when it isn't enabled: an owner's sticks.
const setBy = (s: Stream) => (s.status_by === "owner" ? (s.status_by_login ? `by ${s.status_by_login}, an owner` : "by an owner") : "by the receiver");

async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    list.data = await load();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const addReceiver = () =>
  act(async () => {
    const r = await call(
      api.POST("/enterprises/{enterprise}/ssf/receivers", {
        ...path(),
        body: { name: form.name.trim(), signing_alg: form.signing_alg, ...(form.audience.trim() ? { audience: form.audience.trim() } : {}) },
      }),
    );
    token.value = { name: r.receiver.name, token: r.token };
    Object.assign(form, { name: "", audience: "", signing_alg: "ES256" });
  });
// What a receiver's SETs are signed with, from the next one queued.
const setAlg = (id: string, signing_alg: Alg) =>
  act(() =>
    call(api.PATCH("/enterprises/{enterprise}/ssf/receivers/{receiver_id}", { params: { path: { enterprise: props.enterprise, receiver_id: id } }, body: { signing_alg } })),
  );
const removeReceiver = (id: string) =>
  act(() => done(api.DELETE("/enterprises/{enterprise}/ssf/receivers/{receiver_id}", { params: { path: { enterprise: props.enterprise, receiver_id: id } } })));
const addStream = (id: string) =>
  act(async () => {
    await call(
      api.POST("/enterprises/{enterprise}/ssf/receivers/{receiver_id}/streams", {
        params: { path: { enterprise: props.enterprise, receiver_id: id } },
        body: {
          endpoint_url: push.endpoint_url.trim(),
          include_email: push.include_email,
          ...(push.authorization_header ? { authorization_header: push.authorization_header } : {}),
        },
      }),
    );
    pushing.value = "";
    Object.assign(push, { endpoint_url: "https://", authorization_header: "", include_email: false });
  });
const rotate = (id: string) =>
  act(async () => {
    const r = await call(
      api.POST("/enterprises/{enterprise}/ssf/receivers/{receiver_id}/token", { params: { path: { enterprise: props.enterprise, receiver_id: id } } }),
    );
    token.value = { name: r.receiver.name, token: r.token };
  });
const setEmail = (s: Stream, include_email: boolean) =>
  act(() =>
    call(
      api.PATCH("/enterprises/{enterprise}/ssf/streams/{stream_id}", {
        params: { path: { enterprise: props.enterprise, stream_id: s.id } },
        body: { include_email },
      }),
    ),
  );
const setStatus = (s: Stream, status: Stream["status"]) =>
  act(() =>
    call(api.PATCH("/enterprises/{enterprise}/ssf/streams/{stream_id}", { params: { path: { enterprise: props.enterprise, stream_id: s.id } }, body: { status } })),
  );
const removeStream = (s: Stream) =>
  act(() => done(api.DELETE("/enterprises/{enterprise}/ssf/streams/{stream_id}", { params: { path: { enterprise: props.enterprise, stream_id: s.id } } })));
</script>

<template>
  <section class="box" aria-labelledby="ssft-h">
    <header class="box-header"><h3 id="ssft-h" class="h">Shared Signals receivers</h3></header>
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="!list.data" />
    <div v-else class="box-body stack">
      <p class="small secondary">
        Tell other systems when someone here is frozen, has a session or credential revoked, or a finding is raised or decided about them (OpenID CAEP and
        RISC). A receiver finds Hagane at its configuration URL and makes its streams with its token.
      </p>
      <p class="small secondary">
        Each event names the person by Hagane's address and their Hagane user id, which tells the receiver nothing more about them. A stream can also name them by
        email address: turned on, the receiver learns the address of everyone an event is about.
      </p>
      <CopyLine label="Configuration URL" :text="list.data.configuration_url" />
      <div v-if="token" class="notice stack" role="status">
        <p class="small">The token for {{ token.name }}. Give it to the receiver now: it isn't shown again.</p>
        <CopyLine label="Receiver token" :text="token.token" />
        <div><button type="button" class="btn btn-small" @click="token = null">Done</button></div>
      </div>
      <p v-if="list.data.items.length === 0" class="small secondary">No receivers yet.</p>
      <ul class="plain-list stack">
        <li v-for="r in list.data.items" :key="r.id" class="receiver stack">
          <div class="row">
            <strong>{{ r.name }}</strong>
            <span class="small secondary">token last used {{ when(r.last_used_at) }}</span>
            <span v-if="r.audience" class="small secondary mono">aud {{ r.audience }}</span>
            <select
              v-if="write"
              class="input alg"
              :value="r.signing_alg"
              :disabled="busy"
              :aria-label="`What ${r.name}'s signals are signed with`"
              @change="setAlg(r.id, ($event.target as HTMLSelectElement).value as Alg)"
            >
              <option v-for="(label, a) in algs" :key="a" :value="a">{{ label }}</option>
            </select>
            <span v-else class="small secondary">signed {{ r.signing_alg }}</span>
            <span class="end row">
              <button v-if="write" type="button" class="btn btn-small" :disabled="busy" @click="rotate(r.id)">New token</button>
              <button v-if="write" type="button" class="btn btn-small btn-danger" :disabled="busy" @click="removeReceiver(r.id)">Remove</button>
            </span>
          </div>
          <p v-if="r.token_revoked_at" class="small text-danger" role="status">
            Its token was revoked {{ when(r.token_revoked_at) }}<span v-if="r.token_revoked_reason">: {{ r.token_revoked_reason }}</span><span v-else>.</span> It was found in a push, so
            it opens nothing now: the receiver can't manage or poll its streams until it has a new token. Push streams still deliver.
          </p>
          <p v-if="r.streams.length === 0" class="small secondary">No streams: the receiver hasn't made one.</p>
          <div v-else class="scroll">
            <table class="streams small">
              <thead>
                <tr>
                  <th scope="col">Stream</th>
                  <th scope="col">Events</th>
                  <th scope="col">Names people by</th>
                  <th scope="col">Status</th>
                  <th scope="col">Last delivery</th>
                  <th v-if="write" scope="col"><span class="sr-only">Actions</span></th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="s in r.streams" :key="s.id">
                  <td>
                    <span class="tag tag-outline small">{{ method(s) }}</span> <span class="mono url">{{ s.endpoint_url }}</span>
                    <div v-if="s.description" class="secondary">{{ s.description }}</div>
                  </td>
                  <td>
                    <span v-if="s.events_delivered.length === 0" class="secondary">none</span>
                    <span v-else :title="s.events_delivered.join('\n')">{{ s.events_delivered.map(short).join(", ") }}</span>
                  </td>
                  <td>
                    <label v-if="write" class="check">
                      <input type="checkbox" :checked="s.include_email" :disabled="busy" @change="setEmail(s, ($event.target as HTMLInputElement).checked)" />
                      Email address too
                    </label>
                    <span v-else>{{ s.include_email ? "id and email address" : "id only" }}</span>
                    <div v-if="s.include_email" class="secondary">The receiver sees each person's email address.</div>
                  </td>
                  <td>
                    {{ s.status }}<span v-if="s.status !== 'enabled'" class="secondary"> {{ setBy(s) }}</span
                    ><span v-if="s.status_reason" class="secondary"> ({{ s.status_reason }})</span>
                    <div v-if="s.status !== 'enabled' && s.status_by === 'owner'" class="secondary">The receiver can't change this.</div>
                    <div v-if="s.queued > 0" class="secondary">{{ s.queued }} waiting</div>
                  </td>
                  <td>
                    {{ method(s) === "push" ? when(s.last_success_at) : "polled" }}
                    <div v-if="s.last_error" class="text-danger">{{ s.last_error }}</div>
                  </td>
                  <td v-if="write" class="actions">
                    <button v-if="s.status !== 'enabled'" type="button" class="btn btn-small" :disabled="busy" @click="setStatus(s, 'enabled')">Enable</button>
                    <button v-if="s.status === 'enabled'" type="button" class="btn btn-small" :disabled="busy" @click="setStatus(s, 'paused')">Pause</button>
                    <button v-if="s.status !== 'disabled'" type="button" class="btn btn-small" :disabled="busy" @click="setStatus(s, 'disabled')">Disable</button>
                    <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="removeStream(s)">Remove</button>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
          <template v-if="write">
            <button v-if="pushing !== r.id && r.streams.length < 5" type="button" class="btn btn-small start" @click="pushing = r.id">Add a push stream</button>
            <form v-else-if="pushing === r.id" class="stack" @submit.prevent="addStream(r.id)">
              <fieldset :disabled="busy" class="plain stack">
                <div class="field">
                  <label :for="`ssft-url-${r.id}`">Push to</label>
                  <input :id="`ssft-url-${r.id}`" v-model="push.endpoint_url" type="url" class="input mono" required maxlength="1000" pattern="https://.*" spellcheck="false" :aria-describedby="`ssft-url-hint-${r.id}`" />
                  <p :id="`ssft-url-hint-${r.id}`" class="small secondary">An https:// URL, always: even where the operator allows private addresses, plain http isn't.</p>
                </div>
                <div class="field">
                  <label :for="`ssft-auth-${r.id}`">Authorization header <span class="muted">(optional)</span></label>
                  <input :id="`ssft-auth-${r.id}`" v-model="push.authorization_header" type="password" class="input mono" maxlength="4096" autocomplete="off" />
                </div>
                <label class="check">
                  <input v-model="push.include_email" type="checkbox" />
                  Name people by email address too
                </label>
                <p class="small secondary">
                  Off, each event names the person only by Hagane's address and their user id. On, the receiver also learns the email address of everyone an event is
                  about.
                </p>
                <div class="form-actions">
                  <button type="submit" class="btn btn-primary">Add stream</button>
                  <button type="button" class="btn" @click="pushing = ''">Cancel</button>
                </div>
              </fieldset>
            </form>
          </template>
        </li>
      </ul>
      <form v-if="write" class="stack" @submit.prevent="addReceiver">
        <fieldset :disabled="busy" class="plain stack">
          <div class="field">
            <label for="ssft-name">New receiver</label>
            <input
              id="ssft-name"
              v-model="form.name"
              class="input"
              required
              maxlength="100"
              pattern="[A-Za-z0-9][A-Za-z0-9 ._\-]*"
              title="Letters, digits, spaces, dots, underscores and hyphens, starting with a letter or digit"
              aria-describedby="ssft-name-hint"
              placeholder="Name"
            />
            <p id="ssft-name-hint" class="small secondary">Letters, digits, spaces, dots, underscores and hyphens, starting with a letter or digit; at most 100.</p>
          </div>
          <div class="field">
            <label for="ssft-aud">Audience <span class="muted">(optional: each push stream's URL)</span></label>
            <input id="ssft-aud" v-model="form.audience" class="input mono" maxlength="500" spellcheck="false" />
          </div>
          <div class="field">
            <label for="ssft-alg">Signed with</label>
            <select id="ssft-alg" v-model="form.signing_alg" class="input">
              <option v-for="(label, a) in algs" :key="a" :value="a">{{ label }}</option>
            </select>
          </div>
          <div class="form-actions">
            <button type="submit" class="btn btn-primary">Add receiver</button>
          </div>
        </fieldset>
      </form>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    </div>
  </section>
</template>

<style scoped>
.alg {
  width: auto;
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.plain-list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.receiver {
  border-top: 1px solid var(--color-border);
  padding-top: var(--space-3);
}

.row {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: var(--space-2);
}

.end {
  margin-left: auto;
}

.check {
  display: flex;
  align-items: baseline;
  gap: var(--space-1);
}

.start {
  align-self: flex-start;
}

.url {
  overflow-wrap: anywhere;
}

.scroll {
  overflow-x: auto;
  max-width: 100%;
}

.streams {
  width: 100%;
  border-collapse: collapse;
}

.streams th {
  text-align: left;
  font-weight: 600;
  padding: 0 var(--space-2) var(--space-1) 0;
}

.streams td {
  padding: var(--space-1) var(--space-2) var(--space-1) 0;
  vertical-align: top;
}

.actions {
  white-space: nowrap;
}

.notice {
  padding: var(--space-3);
  border: 1px solid var(--color-border);
  border-radius: var(--radius-default);
}
</style>
