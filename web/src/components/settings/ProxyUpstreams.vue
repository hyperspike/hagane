<script setup lang="ts">
// Org settings › Packages › Dependency proxy: the registries the org's
// pull-through cache reaches, for images and for npm, PyPI and Maven
// packages (listPackageUpstreams, setPackageUpstream,
// deletePackageUpstream; docs/design/dependency-proxy.md). An alias is one
// upstream's per format. A password is write-only: the API only says
// whether there is one.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import { bytes } from "@/lib/format";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Upstream = components["schemas"]["PackageUpstream"];
type Body = components["schemas"]["SetPackageUpstream"];
type Format = components["schemas"]["PackageUpstreamFormat"];

// Each format's public registry, listed off until an owner turns it on,
// at a fixed address.
const publicOf: Record<Format, { alias: string; name: string }> = {
  oci: { alias: "docker.io", name: "Docker Hub" },
  npm: { alias: "npmjs.org", name: "npm" },
  pypi: { alias: "pypi.org", name: "PyPI" },
  maven: { alias: "maven-central", name: "Maven Central" },
};
const formatName: Record<Format, string> = { oci: "Images", npm: "npm", pypi: "PyPI", maven: "Maven" };
const formats = computed<Format[]>(() => {
  const seen = new Set((list.data?.upstreams ?? []).map((u) => u.format));
  return (["oci", "npm", "pypi", "maven"] as Format[]).filter((f) => seen.has(f));
});
const ofFormat = (f: Format) => (list.data?.upstreams ?? []).filter((u) => u.format === f);

const props = defineProps<{ org: string; canWrite: boolean }>();
const list = useLoad(
  () => props.org,
  () => call(api.GET("/orgs/{org}/package-upstreams", { params: { path: { org: props.org } } })),
);

// The form: an upstream being changed, or a new one ("" alias).
type Draft = {
  alias: string;
  format: Format;
  isNew: boolean;
  url: string;
  enabled: boolean;
  username: string;
  password: string;
  passwordAction: "keep" | "set" | "remove";
  hasPassword: boolean;
  images: string;
  blocked: string;
  ttl: number;
  days: number;
};
const draft = ref<Draft | null>(null);
const state = ref({ busy: false, error: "", status: "" });
// hub: the format's public registry, whose address is fixed.
const hub = (u: Upstream | Draft) => u.alias === publicOf[u.format].alias;
const label = (u: Upstream | Draft) => (hub(u) ? publicOf[u.format].name : u.alias);
const lines = (s: string) =>
  s
    .split(/\s+/)
    .map((x) => x.trim())
    .filter(Boolean);

function edit(u: Upstream) {
  draft.value = {
    alias: u.alias,
    format: u.format,
    isNew: false,
    url: u.url,
    enabled: u.enabled,
    username: u.username,
    password: "",
    passwordAction: "keep",
    hasPassword: u.has_password,
    images: u.images.join("\n"),
    blocked: u.blocked.join("\n"),
    ttl: u.tag_ttl_seconds,
    days: u.cache_days,
  };
  state.value = { busy: false, error: "", status: "" };
}
function add() {
  draft.value = {
    alias: "",
    format: formats.value.includes("npm") ? "npm" : (formats.value[0] ?? "oci"),
    isNew: true,
    url: "https://",
    enabled: true,
    username: "",
    password: "",
    passwordAction: "set",
    hasPassword: false,
    images: "",
    blocked: "",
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
    images: lines(d.images),
    blocked: lines(d.blocked),
    tag_ttl_seconds: d.ttl,
    cache_days: d.days,
  };
  if (!hub(d)) body.url = d.url.trim();
  if (d.passwordAction === "set" && d.password !== "") body.password = d.password;
  if (d.passwordAction === "remove") body.password = "";
  state.value = { busy: true, error: "", status: "" };
  try {
    await call(
      api.PUT("/orgs/{org}/package-upstreams/{alias}", { params: { path: { org: props.org, alias: d.alias }, query: { format: d.format } }, body }),
    );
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
    await done(
      api.DELETE("/orgs/{org}/package-upstreams/{alias}", { params: { path: { org: props.org, alias: u.alias }, query: { format: u.format } } }),
    );
    list.data = await call(api.GET("/orgs/{org}/package-upstreams", { params: { path: { org: props.org } } }));
    if (draft.value?.alias === u.alias && draft.value?.format === u.format) draft.value = null;
    state.value.status = hub(u) ? `${label(u)} is back to its default, off.` : "Deleted, with its cache.";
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
        A pull-through cache of other registries, for the members of {{ org }} and its repositories' jobs. The first pull fetches an image or a
        package, and later ones are served from the cache, even when the registry is down. Images are pulled at
        <span class="mono">{address}/{image}</span>, such as <span class="mono">…/proxy/docker.io/alpine:3.20</span>, and a repository can't be named
        <span class="mono">proxy</span> while an image upstream is on. npm, PyPI and Maven packages come from the org's own registry of each: a name
        that isn't there is fetched from an upstream, checked against the hash the upstream gives for it.
      </p>
      <p class="small secondary">
        A package name the org publishes, or has published, is never fetched from an upstream, not even a version only the upstream has; nor is
        anything in npm's <span class="mono">@{{ org.toLowerCase() }}</span> scope.
      </p>
      <p v-if="list.error" class="text-danger" role="alert">{{ failure(list.error) }}</p>
      <p v-else-if="!list.data" class="muted">Loading…</p>
      <template v-else>
        <p class="small secondary">{{ bytes(list.data.used) }} of {{ bytes(list.data.quota) }} cached. Past that, pulls pass through without being kept.</p>
        <template v-for="f in formats" :key="f">
          <h3 class="h-sub">{{ formatName[f] }}</h3>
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
              <tr v-for="u in ofFormat(f)" :key="u.alias">
                <td>
                  <span class="strong">{{ label(u) }}</span>
                  <div class="small secondary mono">{{ u.url }}</div>
                </td>
                <td class="mono small">{{ u.address }}</td>
                <td>
                  {{ u.enabled ? "On" : "Off" }}<span v-if="u.has_password" class="small secondary"> · signs in as {{ u.username || "(a token)" }}</span>
                  <div v-if="u.images.length" class="small secondary">Only {{ u.images.join(", ") }}</div>
                  <div v-if="u.blocked.length" class="small secondary">Never {{ u.blocked.join(", ") }}</div>
                </td>
                <td>{{ bytes(u.used) }}</td>
                <td v-if="canWrite" class="actions">
                  <button type="button" class="btn btn-sm" :aria-label="`Change ${formatName[f]} upstream ${u.alias}`" @click="edit(u)">Change</button>
                  <button
                    v-if="u.created_at"
                    type="button"
                    class="btn btn-sm btn-danger"
                    :disabled="state.busy"
                    :aria-label="`Delete ${formatName[f]} upstream ${u.alias}`"
                    @click="remove(u)"
                  >
                    {{ hub(u) ? "Reset" : "Delete" }}
                  </button>
                </td>
              </tr>
            </tbody>
          </table>
        </template>
        <div v-if="canWrite && !draft">
          <button type="button" class="btn" @click="add">Add an upstream</button>
        </div>
      </template>

      <form v-if="draft" class="form stack" aria-labelledby="proxy-form-h" @submit.prevent="save">
        <h3 id="proxy-form-h" class="h-sub">{{ draft.isNew ? "A new upstream" : `${formatName[draft.format]}: ${label(draft)}` }}</h3>
        <div v-if="draft.isNew" class="field">
          <label for="proxy-format" class="strong">What it serves</label>
          <select id="proxy-format" v-model="draft.format" class="input">
            <option v-for="f in formats" :key="f" :value="f">{{ formatName[f] }}</option>
          </select>
        </div>
        <div v-if="draft.isNew" class="field">
          <label for="proxy-alias" class="strong">Alias</label>
          <input id="proxy-alias" v-model="draft.alias" class="input mono" required maxlength="64" placeholder="nexus" aria-describedby="proxy-alias-help" />
          <span id="proxy-alias-help" class="help" :class="{ 'text-danger': draft.alias && !aliasOK }">Its name: lower case, such as ghcr.io, quay or nexus.</span>
        </div>
        <div v-if="!hub(draft)" class="field">
          <label for="proxy-url" class="strong">Registry address</label>
          <input
            id="proxy-url"
            v-model="draft.url"
            class="input mono"
            type="url"
            required
            maxlength="2048"
            placeholder="https://nexus.example/repository/npm-proxy"
            aria-describedby="proxy-url-help"
          />
          <span id="proxy-url-help" class="help">For PyPI, the index's address above <span class="mono">simple/</span>.</span>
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
          <span id="proxy-password-help" class="help"
            >Sealed, sent to the registry only, and never shown again. A new address's host forgets it. Without a username, a package registry gets it as a
            bearer token.</span
          >
        </fieldset>
        <div class="field">
          <label for="proxy-images" class="strong">{{ draft.format === "oci" ? "Images" : "Packages" }} allowed</label>
          <textarea
            id="proxy-images"
            v-model="draft.images"
            class="input mono"
            rows="3"
            :placeholder="draft.format === 'oci' ? 'library/*' : draft.format === 'maven' ? 'org.apache.*' : '@types/*'"
            aria-describedby="proxy-images-help"
          />
          <span id="proxy-images-help" class="help"
            >One pattern a line, of the registry's own names (Maven's are <span class="mono">group:artifact</span>): <span class="mono">*</span> is any characters.
            None allows every name. Of several upstreams of a format, one with patterns is asked first, and only the first whose patterns allow a name is
            asked.</span
          >
        </div>
        <div class="field">
          <label for="proxy-blocked" class="strong">Never</label>
          <textarea id="proxy-blocked" v-model="draft.blocked" class="input mono" rows="2" aria-describedby="proxy-blocked-help" />
          <span id="proxy-blocked-help" class="help">Patterns of names never pulled from it, whatever is allowed.</span>
        </div>
        <div class="field">
          <label for="proxy-ttl" class="strong">{{ draft.format === "oci" ? "Check tags again after" : "Check a package's versions again after" }} (seconds)</label>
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
