<script setup lang="ts">
// Org settings › Packages › Dependency proxy: the registries the org's
// pull-through cache reaches (listPackageUpstreams, setPackageUpstream,
// deletePackageUpstream; docs/design/dependency-proxy.md). A password is
// write-only: the API only says whether there is one.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { bytes } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Upstream = components["schemas"]["PackageUpstream"];
type Body = components["schemas"]["SetPackageUpstream"];

const props = defineProps<{ org: string; canWrite: boolean }>();
const list = useLoad(
  () => props.org,
  () => call(api.GET("/orgs/{org}/package-upstreams", { params: { path: { org: props.org } } })),
);

// The form: an upstream being changed, or a new one ("" alias).
type Draft = {
  alias: string;
  isNew: boolean;
  url: string;
  enabled: boolean;
  username: string;
  password: string;
  passwordAction: "keep" | "set" | "remove";
  hasPassword: boolean;
  images: string;
  ttl: number;
  days: number;
};
const draft = ref<Draft | null>(null);
const state = ref({ busy: false, error: "", status: "" });
const hub = (u: Upstream | Draft) => u.alias === "docker.io";

function edit(u: Upstream) {
  draft.value = {
    alias: u.alias,
    isNew: false,
    url: u.url,
    enabled: u.enabled,
    username: u.username,
    password: "",
    passwordAction: "keep",
    hasPassword: u.has_password,
    images: u.images.join("\n"),
    ttl: u.tag_ttl_seconds,
    days: u.cache_days,
  };
  state.value = { busy: false, error: "", status: "" };
}
function add() {
  draft.value = {
    alias: "",
    isNew: true,
    url: "https://",
    enabled: true,
    username: "",
    password: "",
    passwordAction: "set",
    hasPassword: false,
    images: "",
    ttl: 600,
    days: 30,
  };
  state.value = { busy: false, error: "", status: "" };
}

const aliasOK = computed(() => !draft.value || /^[a-z0-9]+(?:(?:\.|_|__|-+)[a-z0-9]+)*$/.test(draft.value.alias));

async function save() {
  const d = draft.value;
  if (!d) return;
  const body: Body = {
    enabled: d.enabled,
    username: d.username,
    images: d.images
      .split(/\s+/)
      .map((s) => s.trim())
      .filter(Boolean),
    tag_ttl_seconds: d.ttl,
    cache_days: d.days,
  };
  if (!hub(d)) body.url = d.url.trim();
  if (d.passwordAction === "set" && d.password !== "") body.password = d.password;
  if (d.passwordAction === "remove") body.password = "";
  state.value = { busy: true, error: "", status: "" };
  try {
    await call(api.PUT("/orgs/{org}/package-upstreams/{alias}", { params: { path: { org: props.org, alias: d.alias } }, body }));
    list.data = await call(api.GET("/orgs/{org}/package-upstreams", { params: { path: { org: props.org } } }));
    draft.value = null;
    state.value.status = "Saved.";
  } catch (e) {
    state.value.error = failure(e);
  } finally {
    state.value.busy = false;
  }
}

async function remove(u: Upstream) {
  state.value = { busy: true, error: "", status: "" };
  try {
    await done(api.DELETE("/orgs/{org}/package-upstreams/{alias}", { params: { path: { org: props.org, alias: u.alias } } }));
    list.data = await call(api.GET("/orgs/{org}/package-upstreams", { params: { path: { org: props.org } } }));
    if (draft.value?.alias === u.alias) draft.value = null;
    state.value.status = hub(u) ? "Docker Hub is back to its default, off." : "Deleted, with its cache.";
  } catch (e) {
    state.value.error = failure(e);
  } finally {
    state.value.busy = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="proxy-h">
    <h2 id="proxy-h" class="box-header h">Dependency proxy</h2>
    <div class="box-body stack">
      <p class="small secondary">
        A pull-through cache of other registries' container images, for the members of {{ org }} and its repositories' jobs. Pull
        <span class="mono">{address}/{image}</span>, such as <span class="mono">…/proxy/docker.io/alpine:3.20</span>: the first pull fetches the image, and later ones
        are served from the cache, even when the registry is down. A repository can't be named <span class="mono">proxy</span> while an upstream is on.
      </p>
      <p v-if="list.error" class="text-danger" role="alert">{{ failure(list.error) }}</p>
      <p v-else-if="!list.data" class="muted">Loading…</p>
      <template v-else>
        <p class="small secondary">{{ bytes(list.data.used) }} of {{ bytes(list.data.quota) }} cached. Past that, pulls pass through without being kept.</p>
        <table class="table">
          <thead>
            <tr>
              <th scope="col">Upstream</th>
              <th scope="col">Address</th>
              <th scope="col">State</th>
              <th scope="col">Cached</th>
              <th v-if="canWrite" scope="col"><span class="sr-only">Actions</span></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="u in list.data.upstreams" :key="u.alias">
              <td>
                <span class="strong">{{ hub(u) ? "Docker Hub" : u.alias }}</span>
                <div class="small secondary mono">{{ u.url }}</div>
              </td>
              <td class="mono small">{{ u.address }}</td>
              <td>
                {{ u.enabled ? "On" : "Off" }}<span v-if="u.has_password" class="small secondary"> · signs in as {{ u.username || "(no username)" }}</span>
                <div v-if="u.images.length" class="small secondary">Only {{ u.images.join(", ") }}</div>
              </td>
              <td>{{ bytes(u.used) }}</td>
              <td v-if="canWrite" class="actions">
                <button type="button" class="btn btn-sm" :aria-label="`Change ${u.alias}`" @click="edit(u)">Change</button>
                <button v-if="u.created_at" type="button" class="btn btn-sm btn-danger" :disabled="state.busy" :aria-label="`Delete ${u.alias}`" @click="remove(u)">
                  {{ hub(u) ? "Reset" : "Delete" }}
                </button>
              </td>
            </tr>
          </tbody>
        </table>
        <div v-if="canWrite && !draft">
          <button type="button" class="btn" @click="add">Add an upstream</button>
        </div>
      </template>

      <form v-if="draft" class="form stack" aria-labelledby="proxy-form-h" @submit.prevent="save">
        <h3 id="proxy-form-h" class="h-sub">{{ draft.isNew ? "A new upstream" : hub(draft) ? "Docker Hub" : draft.alias }}</h3>
        <div v-if="draft.isNew" class="field">
          <label for="proxy-alias" class="strong">Alias</label>
          <input id="proxy-alias" v-model="draft.alias" class="input mono" required maxlength="64" placeholder="ghcr.io" aria-describedby="proxy-alias-help" />
          <span id="proxy-alias-help" class="help" :class="{ 'text-danger': draft.alias && !aliasOK }">Its name in addresses: lower case, such as ghcr.io or quay.</span>
        </div>
        <div v-if="!hub(draft)" class="field">
          <label for="proxy-url" class="strong">Registry address</label>
          <input id="proxy-url" v-model="draft.url" class="input mono" type="url" required maxlength="2048" placeholder="https://ghcr.io" />
        </div>
        <label class="check"><input v-model="draft.enabled" type="checkbox" /> On</label>
        <div class="field">
          <label for="proxy-user" class="strong">Username</label>
          <input id="proxy-user" v-model="draft.username" class="input" maxlength="255" autocomplete="off" />
        </div>
        <fieldset class="field">
          <legend class="strong">Password or token</legend>
          <template v-if="draft.hasPassword">
            <label class="check"><input v-model="draft.passwordAction" type="radio" value="keep" /> Keep the one there</label>
            <label class="check"><input v-model="draft.passwordAction" type="radio" value="set" /> Replace it</label>
            <label class="check"><input v-model="draft.passwordAction" type="radio" value="remove" /> Remove it</label>
          </template>
          <input
            v-if="draft.passwordAction === 'set'"
            id="proxy-password"
            v-model="draft.password"
            class="input"
            type="password"
            maxlength="4096"
            autocomplete="new-password"
            aria-label="Password or token"
            aria-describedby="proxy-password-help"
          />
          <span id="proxy-password-help" class="help">Sealed, sent to the registry only, and never shown again. A new address's host forgets it.</span>
        </fieldset>
        <div class="field">
          <label for="proxy-images" class="strong">Images allowed</label>
          <textarea id="proxy-images" v-model="draft.images" class="input mono" rows="3" placeholder="library/*" aria-describedby="proxy-images-help" />
          <span id="proxy-images-help" class="help">One pattern a line, of the registry's own names: <span class="mono">*</span> is any characters. None allows every image.</span>
        </div>
        <div class="field">
          <label for="proxy-ttl" class="strong">Check tags again after (seconds)</label>
          <input id="proxy-ttl" v-model.number="draft.ttl" class="input" type="number" min="0" max="604800" />
        </div>
        <div class="field">
          <label for="proxy-days" class="strong">Keep what isn't pulled for (days)</label>
          <input id="proxy-days" v-model.number="draft.days" class="input" type="number" min="1" max="3650" />
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="state.busy || !aliasOK || !draft.alias">{{ state.busy ? "Saving…" : "Save" }}</button>
          <button type="button" class="btn" @click="draft = null">Cancel</button>
        </div>
      </form>
      <span v-if="state.status" class="text-success" role="status">{{ state.status }}</span>
      <span v-if="state.error" class="text-danger" role="alert">{{ state.error }}</span>
    </div>
  </section>
</template>

<style scoped>
.actions {
  white-space: nowrap;
  text-align: right;
}
</style>
