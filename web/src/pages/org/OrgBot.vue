<script setup lang="ts">
// Org settings › Bots › one bot: its name, description and SPIFFE ID; its
// tokens; and deleting it. Its access comes from teams and collaborator
// roles, set where those are.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { CreateWorkloadToken } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import WorkloadTokens from "@/components/WorkloadTokens.vue";
import { orgSettingsLink, param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const route = useRoute();
const router = useRouter();
const { login: org, can } = useOrg();
const login = computed(() => param(route.params.login));
const path = computed(() => ({ org: org.value, login: login.value }));
const key = computed(() => `${org.value}/${login.value}`);
const canWrite = computed(() => can("org.bots.write"));
const bot = useLoad(key, () => call(api.GET("/orgs/{org}/bots/{login}", { params: { path: path.value } })));

const form = reactive({ display_name: "", description: "", spiffe_id: "" });
watch(() => bot.data, (b) => b && Object.assign(form, { display_name: b.display_name, description: b.description, spiffe_id: b.spiffe_id ?? "" }), { immediate: true });
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  const b = bot.data!;
  const body = {
    ...(form.display_name !== b.display_name ? { display_name: form.display_name } : {}),
    ...(form.description !== b.description ? { description: form.description } : {}),
    ...(form.spiffe_id.trim() !== (b.spiffe_id ?? "") ? { spiffe_id: form.spiffe_id.trim() } : {}),
  };
  if (!Object.keys(body).length) return;
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    bot.data = await call(api.PATCH("/orgs/{org}/bots/{login}", { params: { path: path.value }, body }));
    saved.value = true;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

const tokens = {
  list: () => call(api.GET("/orgs/{org}/bots/{login}/tokens", { params: { path: path.value } })),
  mint: (body: CreateWorkloadToken) => call(api.POST("/orgs/{org}/bots/{login}/tokens", { params: { path: path.value }, body })),
  revoke: (token_id: string) => done(api.DELETE("/orgs/{org}/bots/{login}/tokens/{token_id}", { params: { path: { ...path.value, token_id } } })),
};

const deleting = ref(false);
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/orgs/{org}/bots/{login}", { params: { path: path.value } }));
    await router.push(orgSettingsLink(org.value, "bots"));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <p><RouterLink :to="orgSettingsLink(org, 'bots')" class="small"><Icon name="arrow-left" :size="12" /> Bots</RouterLink></p>
    <ErrorState v-if="bot.error" :error="bot.error" />
    <Loading v-else-if="!bot.data" />
    <template v-else>
      <form class="box" aria-labelledby="bt-h" @submit.prevent="save">
        <h2 id="bt-h" class="box-header h">
          <Avatar :name="bot.data.login" :size="20" />{{ bot.data.login }} <span class="tag tag-outline">bot</span>
          <span class="small secondary created">made <RelTime :at="bot.data.created_at" /></span>
        </h2>
        <fieldset class="pad stack-sm plain" :disabled="!canWrite || busy">
          <div class="field">
            <label for="bt-name">Display name</label>
            <input id="bt-name" v-model="form.display_name" class="input" maxlength="255" />
          </div>
          <div class="field">
            <label for="bt-desc">Description</label>
            <input id="bt-desc" v-model="form.description" class="input" maxlength="2048" />
          </div>
          <div class="field">
            <label for="bt-spiffe">SPIFFE ID</label>
            <input id="bt-spiffe" v-model="form.spiffe_id" class="input mono" maxlength="2048" placeholder="spiffe://example.org/ci" autocomplete="off" spellcheck="false" />
            <p class="help small secondary">The workload identity it is bound to; empty for none.</p>
          </div>
          <div v-if="canWrite" class="form-actions">
            <button type="submit" class="btn btn-primary">Save</button>
            <span v-if="saved" class="small text-success" role="status">Saved.</span>
          </div>
        </fieldset>
      </form>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      <p class="small secondary">Give it access by adding it to a team, or as a collaborator on a repository.</p>

      <WorkloadTokens v-if="canWrite" kind="bot" :scope-key="key" :list="tokens.list" :mint="tokens.mint" :revoke="tokens.revoke" />

      <section v-if="canWrite" class="box danger" aria-labelledby="btd-h">
        <h2 id="btd-h" class="box-header h">Delete this bot</h2>
        <div class="pad stack-sm">
          <p class="small secondary">Its tokens stop working and it loses its teams and roles, at once. Its login stays taken.</p>
          <p v-if="!deleting"><button type="button" class="btn" @click="deleting = true">Delete {{ bot.data.login }}…</button></p>
          <p v-else class="field-row">
            <button type="button" class="btn btn-danger" :disabled="busy" @click="remove">Delete bot</button>
            <button type="button" class="btn" @click="deleting = false">Cancel</button>
          </p>
        </div>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
}

.created {
  margin-left: auto;
  font-weight: normal;
}

.pad {
  padding: var(--space-4);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p,
.stack > p {
  margin: 0;
}

.danger {
  border-color: var(--color-danger-bg);
}
</style>
