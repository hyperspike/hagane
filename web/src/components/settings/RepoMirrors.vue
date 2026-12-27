<script setup lang="ts">
// The repo's mirrors (listRepoMirrors and the rest, D9): fetched from one
// remote (pull), or pushed to up to 10 (push). Secrets go in, never out.
import { reactive, ref } from "vue";
import { api } from "@/api/client";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const bump = ref(0);
const mirrors = useLoad(
  () => [repoRef.value, bump.value],
  () => call(api.GET("/repos/{owner}/{repo}/mirrors", { params: { path: repoRef.value } })),
);
const form = reactive({ direction: "push" as "pull" | "push", url: "", username: "", secret: "", knownHosts: "", hours: "" });
const busy = ref(false);
const error = ref("");
const status = ref("");

async function act(f: () => Promise<unknown>, done = "") {
  busy.value = true;
  error.value = status.value = "";
  try {
    await f();
    status.value = done;
    bump.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const add = () =>
  act(async () => {
    const hosts = form.knownHosts.split("\n").map((l) => l.trim()).filter(Boolean);
    await call(
      api.POST("/repos/{owner}/{repo}/mirrors", {
        params: { path: repoRef.value },
        body: {
          direction: form.direction,
          url: form.url.trim(),
          ...(form.username.trim() ? { username: form.username.trim() } : {}),
          ...(form.secret ? { secret: form.secret } : {}),
          ...(hosts.length ? { known_hosts: hosts } : {}),
          ...(form.hours ? { every_seconds: Math.round(Number(form.hours) * 3600) } : {}),
        },
      }),
    );
    Object.assign(form, { url: "", username: "", secret: "", knownHosts: "", hours: "" });
  }, "Added; it runs within a minute.");
const path = (id: string) => ({ params: { path: { ...repoRef.value, id } } });
const sync = (id: string) => act(() => call(api.POST("/repos/{owner}/{repo}/mirrors/{id}/sync", path(id))), "It runs within a minute.");
const toggle = (id: string, enabled: boolean) => act(() => call(api.PATCH("/repos/{owner}/{repo}/mirrors/{id}", { ...path(id), body: { enabled } })));
const remove = (id: string) => act(() => call(api.DELETE("/repos/{owner}/{repo}/mirrors/{id}", path(id))));
const isSSH = () => !/^https?:\/\//.test(form.url.trim()) && form.url.trim() !== "";
</script>

<template>
  <section class="box" aria-labelledby="mirrors-h">
    <header class="box-header"><h2 id="mirrors-h" class="h-section">Mirrors</h2></header>
    <p v-if="mirrors.error" class="box-body text-danger" role="alert">{{ failure(mirrors.error) }}</p>
    <p v-else-if="!mirrors.data" class="box-body muted">Loading…</p>
    <template v-else>
      <ul v-if="mirrors.data.items.length" class="list">
        <li v-for="m in mirrors.data.items" :key="m.id" class="box-row mirror">
          <div class="stack-tight grow">
            <span><span class="tag tag-outline">{{ m.direction === "pull" ? "Pulled from" : "Pushed to" }}</span> <span class="mono">{{ m.url }}</span></span>
            <span class="small secondary">
              <template v-if="!m.enabled">Off. </template>
              <template v-if="m.last_at">Last run <RelTime :at="m.last_at" />: {{ m.last_status === "ok" ? "fine" : m.last_status }}. </template>
              <template v-else>Not run yet. </template>
              Every {{ Math.round(m.every_seconds / 360) / 10 }} h<template v-if="m.direction === 'push'"> and after each push</template>.
            </span>
            <span v-if="m.last_error" class="small text-danger">{{ m.last_error }}</span>
          </div>
          <button type="button" class="btn btn-small" :disabled="busy || !m.enabled" @click="sync(m.id)">Run now</button>
          <button type="button" class="btn btn-small" :disabled="busy" @click="toggle(m.id, !m.enabled)">{{ m.enabled ? "Turn off" : "Turn on" }}</button>
          <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(m.id)">Remove</button>
        </li>
      </ul>
      <form class="box-body form" @submit.prevent="add">
        <p class="help">
          A pull mirror fetches this repository from a remote, and nobody can push to it meanwhile. A push mirror pushes it to a remote after each push.
          Secrets are kept sealed and only lent to the git store for each run.
        </p>
        <div class="field-row">
          <label class="field-label" for="m-dir">Direction</label>
          <select id="m-dir" v-model="form.direction" class="input">
            <option value="push">Push to a remote</option>
            <option value="pull">Pull from a remote</option>
          </select>
        </div>
        <label class="field-label" for="m-url">Remote URL</label>
        <input id="m-url" v-model="form.url" class="input mono" required placeholder="https://github.com/org/repo.git or git@host:org/repo.git" />
        <label class="field-label" for="m-user">User <span class="muted">(x-access-token for a GitHub token)</span></label>
        <input id="m-user" v-model="form.username" class="input" autocomplete="off" />
        <label class="field-label" for="m-secret">Token, password or SSH private key</label>
        <textarea id="m-secret" v-model="form.secret" class="input mono" rows="2" autocomplete="off" spellcheck="false" />
        <template v-if="isSSH()">
          <label class="field-label" for="m-hosts">The host's keys, as known_hosts lines</label>
          <textarea id="m-hosts" v-model="form.knownHosts" class="input mono" rows="2" required />
        </template>
        <label class="field-label" for="m-hours">Every how many hours <span class="muted">(8 to pull, 1 to push, by default)</span></label>
        <input id="m-hours" v-model="form.hours" class="input input-small" type="number" min="0.17" max="168" step="any" />
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="busy || !form.url.trim()">Add mirror</button>
          <span v-if="status" class="text-success" role="status">{{ status }}</span>
          <span v-if="error" class="text-danger" role="alert">{{ error }}</span>
        </div>
      </form>
    </template>
  </section>
</template>

<style scoped>
.mirror {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.grow {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}
</style>
