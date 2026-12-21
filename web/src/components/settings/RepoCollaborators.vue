<script setup lang="ts">
// People, bots and agents with a role on this repo, besides their teams.
// A role counts only while they are a member of the org.
import { ref } from "vue";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { ownerLink } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { usePaged } from "@/lib/paged";
import { useRepo } from "@/lib/repo";
import { session } from "@/lib/session";

defineProps<{ canWrite: boolean }>();
const { ref: repoRef } = useRepo();
const list = usePaged(repoRef, (cursor) =>
  call(api.GET("/repos/{owner}/{repo}/collaborators", { params: { path: repoRef.value, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);

// Built-in repo roles, then the enterprise's own.
const roles = ref(["read", "write", "maintain", "admin"]);
if (session.user?.enterprise) {
  void call(api.GET("/enterprises/{enterprise}/roles", { params: { path: { enterprise: session.user.enterprise }, query: { level: "repo", limit: 100 } } }))
    .then((p) => {
      const custom = p.items.filter((r) => !r.builtin).map((r) => r.name);
      roles.value = [...roles.value, ...custom];
    })
    .catch(() => {});
}

const login = ref("");
const role = ref("write");
const busy = ref("");
const error = ref("");

async function setRole(who: string, r: string) {
  busy.value = who;
  error.value = "";
  try {
    const c = await call(api.PUT("/repos/{owner}/{repo}/collaborators/{login}", { params: { path: { ...repoRef.value, login: who } }, body: { role: r } }));
    const i = list.items.findIndex((x) => x.login === c.login);
    if (i >= 0) list.items[i] = c;
    else list.items.unshift(c);
    return true;
  } catch (e) {
    error.value = failure(e);
    return false;
  } finally {
    busy.value = "";
  }
}

async function add() {
  if (await setRole(login.value.trim(), role.value)) login.value = "";
}

async function remove(who: string) {
  busy.value = who;
  error.value = "";
  const r = await api.DELETE("/repos/{owner}/{repo}/collaborators/{login}", { params: { path: { ...repoRef.value, login: who } } });
  busy.value = "";
  if (!r.response.ok) error.value = failure(await call(Promise.resolve(r)).catch((e: unknown) => e));
  else list.items.splice(list.items.findIndex((x) => x.login === who), 1);
}
</script>

<template>
  <section class="box" aria-labelledby="collab-h">
    <header class="box-header"><h2 id="collab-h" class="h-section">Collaborators</h2></header>
    <form v-if="canWrite" class="form add" @submit.prevent="add">
      <div class="field-row">
        <label for="c-login" class="sr-only">Login</label>
        <input id="c-login" v-model="login" class="input grow" placeholder="Login of a member of the org" required autocomplete="off" spellcheck="false" />
        <label for="c-role" class="sr-only">Role</label>
        <select id="c-role" v-model="role" class="input">
          <option v-for="r in roles" :key="r" :value="r">{{ r }}</option>
        </select>
        <button type="submit" class="btn" :disabled="!!busy || !login.trim()">Add</button>
      </div>
    </form>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="list.loading" />
    <p v-else-if="list.items.length === 0" class="box-empty">No collaborators: access comes from the org's teams and roles.</p>
    <ul v-else class="rows">
      <li v-for="c in list.items" :key="c.login" class="box-row">
        <Avatar :name="c.login" :size="20" :square="c.kind !== 'user'" />
        <RouterLink :to="ownerLink(c.login)" class="strong">{{ c.login }}</RouterLink>
        <span v-if="c.display_name" class="muted ellipsis">{{ c.display_name }}</span>
        <span v-if="c.kind !== 'user'" class="tag tag-outline">{{ c.kind === "bot" ? "Bot" : "Agent" }}</span>
        <span v-if="!c.active" class="tag tag-outline" title="Not a member of the org, so the role doesn't count">Inactive</span>
        <span class="spacer" />
        <template v-if="canWrite">
          <label :for="`role-${c.login}`" class="sr-only">Role of {{ c.login }}</label>
          <select :id="`role-${c.login}`" class="input input-small" :value="c.role" :disabled="busy === c.login" @change="setRole(c.login, ($event.target as HTMLSelectElement).value)">
            <option v-for="r in roles.includes(c.role) ? roles : [...roles, c.role]" :key="r" :value="r">{{ r }}</option>
          </select>
          <button type="button" class="btn btn-small" :disabled="busy === c.login" :aria-label="`Remove ${c.login}`" @click="remove(c.login)">Remove</button>
        </template>
        <span v-else class="tag">{{ c.role }}</span>
      </li>
      <LoadMore v-if="list.next" :loading="list.loadingMore" @more="list.more" />
    </ul>
  </section>
</template>

<style scoped>
.add {
  padding-bottom: 0;
}

.grow {
  flex: 1;
  min-width: 200px;
}

.rows {
  list-style: none;
  margin: var(--space-3) 0 0;
  padding: 0;
}

.spacer {
  flex: 1;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
