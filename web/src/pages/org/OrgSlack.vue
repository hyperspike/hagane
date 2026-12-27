<script setup lang="ts">
// Org settings › Slack (D12): install this server's Slack app in the
// organization's workspace, or disconnect it.
import { ref } from "vue";
import { api } from "@/api/client";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login } = useOrg();
const bump = ref(0);
const slack = useLoad(
  () => [login.value, bump.value],
  () => call(api.GET("/orgs/{org}/integrations/slack", { params: { path: { org: login.value } } })),
);
const busy = ref(false);
const error = ref("");
async function install() {
  busy.value = true;
  error.value = "";
  try {
    const r = await call(api.POST("/orgs/{org}/integrations/slack/install", { params: { path: { org: login.value } } }));
    window.location.assign(r.authorize_url);
  } catch (e) {
    error.value = failure(e);
    busy.value = false;
  }
}
async function disconnect() {
  busy.value = true;
  error.value = "";
  try {
    await call(api.DELETE("/orgs/{org}/integrations/slack", { params: { path: { org: login.value } } }));
    bump.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="sl-h">
    <header class="box-header"><h2 id="sl-h" class="h-section">Slack</h2></header>
    <p v-if="slack.error" class="box-row text-danger" role="alert">{{ failure(slack.error) }}</p>
    <p v-else-if="!slack.data" class="box-row muted">Loading…</p>
    <template v-else>
      <div class="box-row stack-tight">
        <p class="small secondary">
          In Slack, links to this server's public repositories, issues and pull requests unfurl, and <code>/hagane</code> answers each
          person, privately, with what their own Hagane account may read once they link it with <code>/hagane login</code>.
          For messages about what happens, add a Slack webhook too.
        </p>
        <p v-if="!slack.data.available" class="small">
          This server has no Slack app yet. Its operator registers one and sets HAGANE_SLACK_CLIENT_ID, HAGANE_SLACK_CLIENT_SECRET
          and HAGANE_SLACK_SIGNING_SECRET.
        </p>
        <p v-else-if="slack.data.connected">
          Connected to <strong>{{ slack.data.team_name }}</strong>
          <template v-if="slack.data.installed_at">, <RelTime :at="slack.data.installed_at" /></template>
          <template v-if="slack.data.installed_by"> by {{ slack.data.installed_by.login }}</template>.
        </p>
      </div>
      <div v-if="slack.data.available" class="box-row">
        <button v-if="!slack.data.connected" type="button" class="btn btn-primary" :disabled="busy" @click="install">Add to Slack</button>
        <template v-else>
          <button type="button" class="btn" :disabled="busy" @click="install">Install again</button>
          <button type="button" class="btn btn-danger" :disabled="busy" @click="disconnect">Disconnect</button>
        </template>
      </div>
    </template>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
  </section>
</template>
