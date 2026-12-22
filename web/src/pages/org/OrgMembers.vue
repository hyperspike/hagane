<script setup lang="ts">
// Org settings › Members: who belongs, with their org role; those who are
// members only through a team say so. Those who may, add people, change
// roles and remove them.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { ownerLink } from "@/lib/links";
import { call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { usePaged } from "@/lib/paged";
import { useRoleNames } from "@/lib/roles";
import { session } from "@/lib/session";

const { login: org, can } = useOrg();
const canWrite = computed(() => can("org.members.write"));
const round = ref(0);
const members = usePaged(
  () => `${org.value}#${round.value}`,
  (cursor) => call(api.GET("/orgs/{org}/members", { params: { path: { org: org.value }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const roles = useRoleNames("org");
const who = ref("");
const role = ref("member");
const busy = ref("");
const error = ref("");
const removing = ref("");

async function set(login: string, r: string) {
  busy.value = login;
  error.value = "";
  try {
    await call(api.PUT("/orgs/{org}/members/{login}", { params: { path: { org: org.value, login } }, body: { role: r } }));
    round.value++;
    return true;
  } catch (e) {
    error.value = failure(e);
    return false;
  } finally {
    busy.value = "";
  }
}
async function add() {
  if (await set(who.value.trim(), role.value)) who.value = "";
}
async function remove(login: string) {
  busy.value = login;
  error.value = "";
  try {
    await done(api.DELETE("/orgs/{org}/members/{login}", { params: { path: { org: org.value, login } } }));
    removing.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}
const kindWords: Record<string, string> = { bot: "bot", agent: "agent" };
</script>

<template>
  <section class="box" aria-labelledby="om-h">
    <h2 id="om-h" class="box-header h">Members</h2>
    <form v-if="canWrite" class="add field-row" @submit.prevent="add">
      <label for="om-login" class="sr-only">Login</label>
      <input id="om-login" v-model="who" class="input grow" placeholder="Login to add" autocomplete="off" spellcheck="false" />
      <label for="om-role" class="sr-only">Role</label>
      <select id="om-role" v-model="role" class="input">
        <option v-for="r in roles" :key="r" :value="r">{{ r }}</option>
      </select>
      <button type="submit" class="btn btn-primary" :disabled="!!busy || !who.trim()">Add member</button>
    </form>
    <p v-if="error" class="text-danger pad" role="alert">{{ error }}</p>
    <ErrorState v-if="members.error" :error="members.error" />
    <Loading v-else-if="members.loading" />
    <p v-else-if="!members.items.length" class="box-empty">No members.</p>
    <ul v-else class="list">
      <li v-for="m in members.items" :key="m.login" class="box-row member">
        <Avatar :name="m.login" :size="32" />
        <div class="main">
          <p>
            <RouterLink :to="ownerLink(m.login)" class="strong">{{ m.login }}</RouterLink>
            {{ " " }}<span v-if="m.display_name" class="secondary">{{ m.display_name }}</span>
            <span v-if="kindWords[m.kind]" class="tag tag-outline">{{ kindWords[m.kind] }}</span>
            <span v-if="m.login === session.user?.login" class="tag tag-outline">You</span>
          </p>
          <p v-if="!m.direct" class="small muted">A member through a team</p>
        </div>
        <template v-if="canWrite && m.direct">
          <label :for="`om-r-${m.login}`" class="sr-only">Role of {{ m.login }}</label>
          <select :id="`om-r-${m.login}`" :value="m.role" class="input input-small" :disabled="busy === m.login" @change="set(m.login, ($event.target as HTMLSelectElement).value)">
            <option v-for="r in roles.includes(m.role) ? roles : [m.role, ...roles]" :key="r" :value="r">{{ r }}</option>
          </select>
          <button v-if="removing !== m.login" type="button" class="btn btn-small" :aria-label="`Remove ${m.login}`" @click="removing = m.login">Remove</button>
          <span v-else class="field-row">
            <button type="button" class="btn btn-small btn-danger" :disabled="busy === m.login" @click="remove(m.login)">Remove {{ m.login }}</button>
            <button type="button" class="btn btn-small" @click="removing = ''">Cancel</button>
          </span>
        </template>
        <span v-else class="small secondary">{{ m.direct ? m.role : "" }}</span>
      </li>
    </ul>
    <LoadMore v-if="members.next" :loading="members.loadingMore" @more="members.more" />
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.add {
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.pad {
  margin: 0;
  padding: var(--space-2) var(--space-4);
}

.grow {
  flex: 1;
  min-width: 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.member {
  gap: var(--space-3);
}

.main {
  flex: 1;
  min-width: 0;
}

.main p {
  margin: 0;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
