<script setup lang="ts">
// Org settings › Blocked people (docs/design/impersonation-and-abuse.md): who
// may read the org's public repositories but not comment, open issues or
// pull requests, react or push there. A block from an abuse report lands
// here too. Members aren't blocked: they're removed, or frozen.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login } = useOrg();
const round = ref(0);
const path = computed(() => ({ org: login.value }));
const list = useLoad(
  () => `${login.value}#blocks#${round.value}`,
  async () => (await call(api.GET("/orgs/{org}/blocks", { params: { path: path.value } }))).items,
);

const form = reactive({ login: "", reason: "", busy: false, error: "" });
async function block() {
  form.busy = true;
  form.error = "";
  try {
    await done(api.PUT("/orgs/{org}/blocks/{login}", { params: { path: { ...path.value, login: form.login.trim() } }, body: { reason: form.reason.trim() } }));
    form.login = "";
    form.reason = "";
    round.value++;
  } catch (e) {
    form.error = failure(e);
  } finally {
    form.busy = false;
  }
}
const error = ref("");
const busy = ref("");
async function unblock(who: string) {
  error.value = "";
  busy.value = who;
  try {
    await done(api.DELETE("/orgs/{org}/blocks/{login}", { params: { path: { ...path.value, login: who } } }));
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Blocked people</h2>
      <p class="secondary small intro">
        Someone blocked here can still read the organization's public repositories, but can't comment, open issues or pull requests, react, or push to them. They aren't
        told. A member can't be blocked: freeze them in the organization, or remove them.
      </p>
    </div>
    <form class="box" aria-labelledby="ob-new" @submit.prevent="block">
      <div class="box-header"><h3 id="ob-new" class="hh">Block someone</h3></div>
      <div class="box-body stack">
        <div class="field-row">
          <label for="ob-login" class="sr-only">Login</label>
          <input id="ob-login" v-model="form.login" class="input" placeholder="Login" autocomplete="off" spellcheck="false" required />
          <label for="ob-reason" class="sr-only">Reason</label>
          <input id="ob-reason" v-model="form.reason" class="input grow" placeholder="Why (for the other owners and the audit log)" maxlength="500" />
          <button type="submit" class="btn" :disabled="form.busy || !form.login.trim()"><Icon name="blocked" />Block</button>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
      </div>
    </form>
    <section class="box" aria-labelledby="ob-h">
      <div class="box-header"><h3 id="ob-h" class="hh">Blocked</h3></div>
      <p v-if="error" class="box-body text-danger" role="alert">{{ error }}</p>
      <ErrorState v-if="list.error" :error="list.error" />
      <Loading v-else-if="!list.data" />
      <p v-else-if="!list.data.length" class="box-empty">No one is blocked.</p>
      <ul v-else class="list">
        <li v-for="b in list.data" :key="b.login" class="box-row item">
          <div class="grow">
            <p><strong>{{ b.login }}</strong></p>
            <p v-if="b.reason" class="small reason">{{ b.reason }}</p>
            <p class="small secondary">Blocked by {{ b.blocked_by }} <RelTime :at="b.created_at" /></p>
          </div>
          <button type="button" class="btn btn-small" :disabled="busy === b.login" :aria-label="`Unblock ${b.login}`" @click="unblock(b.login)">Unblock</button>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
}

.item p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.reason {
  white-space: pre-wrap;
  word-break: break-word;
}
</style>
