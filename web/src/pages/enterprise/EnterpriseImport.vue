<script setup lang="ts">
// Enterprise settings › Imports › one connection: whether it works, where
// its App is installed, which organizations may use it, and its secret,
// which goes in and never comes back out.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { expiresSoon } from "@/lib/imports";
import { param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

const route = useRoute();
const router = useRouter();
const { slug, can } = useEnterprise();
const write = computed(() => can("enterprise.imports.write"));
const id = computed(() => param(route.params.id));
const path = computed(() => ({ enterprise: slug.value, connection_id: id.value }));
const conn = useLoad(
  () => `${slug.value}/${id.value}`,
  () => call(api.GET("/enterprises/{enterprise}/import-connections/{connection_id}", { params: { path: path.value } })),
);
const form = reactive({ name: "", orgs: "", secret: "" });
watch(
  () => conn.data,
  (c) => c && Object.assign(form, { name: c.name, orgs: c.orgs.join(" "), secret: "" }),
  { immediate: true },
);

const test = ref<components["schemas"]["ImportConnectionTest"]>();
const testing = ref(false);
const testError = ref("");
async function check() {
  testing.value = true;
  testError.value = "";
  try {
    test.value = await call(api.POST("/enterprises/{enterprise}/import-connections/{connection_id}/test", { params: { path: path.value } }));
  } catch (e) {
    testError.value = failure(e);
  } finally {
    testing.value = false;
  }
}
// Looked at as the page opens: right after an App is made, where to
// install it is what comes next.
watch(
  () => conn.data?.id,
  (c) => {
    test.value = undefined;
    if (c && write.value) void check();
  },
  { immediate: true },
);

const busy = ref(false);
const saved = ref(false);
const error = ref("");
async function save() {
  busy.value = true;
  saved.value = false;
  error.value = "";
  const secret = form.secret.trim();
  try {
    conn.data = await call(
      api.PATCH("/enterprises/{enterprise}/import-connections/{connection_id}", {
        params: { path: path.value },
        body: {
          name: form.name.trim(),
          orgs: form.orgs.split(/[\s,]+/).filter(Boolean),
          ...(secret ? (conn.data?.auth === "app" ? { private_key: form.secret } : { token: secret }) : {}),
        },
      }),
    );
    saved.value = true;
    if (secret) void check();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function readKey(e: Event) {
  const f = (e.target as HTMLInputElement).files?.[0];
  form.secret = f ? await f.text() : "";
}
async function remove() {
  if (!confirm(`Delete the connection ${conn.data?.name}? Its secret is deleted here. What was imported through it stays.`)) return;
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/import-connections/{connection_id}", { params: { path: path.value } }));
    await router.replace({ name: "enterprise-imports", params: { enterprise: slug.value } });
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <p class="back">
      <RouterLink :to="{ name: 'enterprise-imports', params: { enterprise: slug } }" class="small"><Icon name="arrow-left" :size="12" /> Imports</RouterLink>
    </p>
    <ErrorState v-if="conn.error" :error="conn.error" />
    <Loading v-else-if="!conn.data" />
    <template v-else>
      <section class="box" aria-labelledby="ii-h">
        <header class="box-header top">
          <h2 id="ii-h" class="hh">{{ conn.data.name }}</h2>
          <span class="tag tag-outline">{{ conn.data.auth === "app" ? "App" : conn.data.auth === "oauth" ? "OAuth" : "Token" }}</span>
          <span class="spacer" />
          <button v-if="write" type="button" class="btn btn-small" :disabled="testing" @click="check"><Icon name="sync" />{{ testing ? "Checking…" : "Check it" }}</button>
        </header>
        <div class="pad" aria-live="polite">
          <p>
            {{ conn.data.account }} on <span class="mono">{{ conn.data.host }}</span
            ><template v-if="conn.data.app_url"
              >, <a :href="conn.data.app_url" target="_blank" rel="noopener noreferrer">App {{ conn.data.app_id }}</a></template
            >
          </p>
          <p v-if="conn.data.expires_at" class="small" :class="expiresSoon(conn.data.expires_at) ? 'text-attention' : 'secondary'">Its token expires <RelTime :at="conn.data.expires_at" />.</p>
          <p v-if="testError" class="text-danger" role="alert">{{ testError }}</p>
          <template v-else-if="test">
            <p v-if="test.problem" class="text-danger"><Icon name="alert" /> {{ test.problem }}</p>
            <p v-else class="text-success"><Icon name="check" /> It works.</p>
            <template v-if="conn.data.auth === 'app' && !test.problem">
              <ul v-if="test.installations.length" class="list">
                <li v-for="i in test.installations" :key="i.account">
                  Installed on <a v-if="i.url" :href="i.url" target="_blank" rel="noopener noreferrer">{{ i.account }}</a
                  ><strong v-else>{{ i.account }}</strong
                  >, {{ i.all_repos ? "every repository" : "chosen repositories" }}
                  <span v-if="i.suspended" class="text-danger">— suspended</span>
                  <span v-else-if="i.missing_permissions.length" class="text-attention">— not given: {{ i.missing_permissions.join(", ") }}</span>
                </li>
              </ul>
              <p v-else>It isn't installed anywhere, so it can read nothing yet.</p>
              <p v-if="test.install_url">
                <a :href="test.install_url" target="_blank" rel="noopener noreferrer" class="btn btn-small" :class="{ 'btn-primary': !test.installations.length }"
                  ><Icon name="mark-github" />Install it on GitHub</a
                >
              </p>
            </template>
          </template>
          <p v-else-if="conn.data.problem" class="text-danger"><Icon name="alert" /> {{ conn.data.problem }}</p>
          <p v-else class="small secondary">Checked <RelTime :at="conn.data.checked_at" />.</p>
        </div>
      </section>

      <form class="box" aria-labelledby="is-h" @submit.prevent="save">
        <h2 id="is-h" class="box-header hh">Settings</h2>
        <fieldset class="pad plain" :disabled="!write || busy">
          <div class="field">
            <label for="ii-name">Name</label>
            <input id="ii-name" v-model="form.name" class="input" required maxlength="100" />
          </div>
          <div class="field">
            <label for="ii-orgs">Organizations that may import through it</label>
            <input id="ii-orgs" v-model="form.orgs" class="input mono" autocomplete="off" spellcheck="false" placeholder="acme platform" />
            <p class="help small secondary">Separated by spaces. Their owners can import, and read, whatever the connection can.</p>
          </div>
          <div v-if="conn.data.auth !== 'oauth'" class="field">
            <template v-if="conn.data.auth === 'app'">
              <label for="ii-key">Replace the private key</label>
              <input id="ii-key" type="file" accept=".pem" @change="readKey" />
            </template>
            <template v-else>
              <label for="ii-token">Replace the token</label>
              <input id="ii-token" v-model="form.secret" type="password" class="input mono" maxlength="1000" autocomplete="off" />
            </template>
          </div>
          <div v-if="write" class="form-actions">
            <button type="submit" class="btn btn-primary">Save</button>
            <button type="button" class="btn btn-danger" :disabled="conn.data.in_use" @click="remove">Delete</button>
            <span v-if="conn.data.in_use" class="small secondary">An import that isn't over uses it.</span>
            <span v-if="saved" class="small text-success" role="status">Saved.</span>
          </div>
          <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
        </fieldset>
      </form>
    </template>
  </div>
</template>

<style scoped>
.back {
  margin: 0;
}

.top {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.pad p {
  margin: 0;
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.list {
  margin: 0;
  padding-left: var(--space-4);
}
</style>
