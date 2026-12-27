<script setup lang="ts">
// Org settings › Jira (D12): a Jira Cloud site whose issues' development
// panels show the org's commits, branches and pull requests that name them.
import { reactive, ref } from "vue";
import { api } from "@/api/client";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login } = useOrg();
const bump = ref(0);
const jira = useLoad(
  () => [login.value, bump.value],
  () => call(api.GET("/orgs/{org}/integrations/jira", { params: { path: { org: login.value } } })),
);
const form = reactive({ site: "", id: "", secret: "", open: false });
const busy = ref(false);
const error = ref("");
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    bump.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const save = () =>
  act(async () => {
    await call(
      api.PUT("/orgs/{org}/integrations/jira", {
        params: { path: { org: login.value } },
        body: { site_url: form.site.trim(), client_id: form.id.trim(), client_secret: form.secret },
      }),
    );
    Object.assign(form, { secret: "", open: false });
  });
const disconnect = () => act(() => call(api.DELETE("/orgs/{org}/integrations/jira", { params: { path: { org: login.value } } })));
</script>

<template>
  <section class="box" aria-labelledby="jr-h">
    <header class="box-header"><h2 id="jr-h" class="h-section">Jira</h2></header>
    <p class="box-row small secondary">
      Commits, branches and pull requests that name a Jira issue (PROJ-123, in a commit message, a branch's name or a pull request's
      title) show in that issue's development panel. Make OAuth credentials for development information in Jira (Settings › Apps ›
      OAuth credentials) and give them here. To link PROJ-123 in Hagane to Jira, add an autolink too.
    </p>
    <p v-if="jira.error" class="box-row text-danger" role="alert">{{ failure(jira.error) }}</p>
    <p v-else-if="!jira.data" class="box-row muted">Loading…</p>
    <template v-else>
      <div v-if="jira.data.connected" class="box-row stack-tight">
        <p>Connected to <a :href="jira.data.site_url" rel="noopener">{{ jira.data.site_url }}</a> as {{ jira.data.client_id }}.</p>
        <p v-if="jira.data.last_at" class="small" :class="jira.data.last_status === 'failed' ? 'text-danger' : 'secondary'">
          Last sent <RelTime :at="jira.data.last_at" />{{ jira.data.last_status === "failed" ? ": " + jira.data.last_error : "." }}
        </p>
        <p v-else class="small secondary">Nothing sent yet.</p>
      </div>
      <div class="box-row">
        <button v-if="!form.open" type="button" class="btn" :class="{ 'btn-primary': !jira.data.connected }" @click="form.open = true">
          {{ jira.data.connected ? "Change" : "Connect Jira" }}
        </button>
        <button v-if="jira.data.connected" type="button" class="btn btn-danger" :disabled="busy" @click="disconnect">Disconnect</button>
      </div>
      <form v-if="form.open" class="box-row form" @submit.prevent="save">
        <label class="field">Site <input v-model="form.site" class="input" required placeholder="https://acme.atlassian.net" /></label>
        <label class="field">Client id <input v-model="form.id" class="input mono" required autocomplete="off" /></label>
        <label class="field">Secret <input v-model="form.secret" class="input mono" type="password" required autocomplete="off" /></label>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="busy">Connect</button>
          <button type="button" class="btn" @click="form.open = false">Cancel</button>
        </div>
      </form>
    </template>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
  </section>
</template>

<style scoped>
.form {
  flex-wrap: wrap;
  gap: var(--space-2);
  align-items: flex-end;
}
</style>
