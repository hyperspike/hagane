<script setup lang="ts">
// Org settings › Bots: the org's service identities, and making one. A bot
// is a member of the org and gets access as anyone does, through teams and
// collaborator roles.
import { computed, reactive, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { orgBotLink } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { usePaged } from "@/lib/paged";

const { login: org, can } = useOrg();
const router = useRouter();
const canWrite = computed(() => can("org.bots.write"));
const bots = usePaged(
  () => org.value,
  (cursor) => call(api.GET("/orgs/{org}/bots", { params: { path: { org: org.value }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const making = ref(false);
const form = reactive({ login: "", display_name: "", description: "", spiffe_id: "", busy: false, error: "" });
const valid = computed(() => /^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$/.test(form.login) && (!form.spiffe_id || form.spiffe_id.startsWith("spiffe://")));
async function make() {
  form.busy = true;
  form.error = "";
  try {
    const b = await call(
      api.POST("/orgs/{org}/bots", {
        params: { path: { org: org.value } },
        body: {
          login: form.login,
          ...(form.display_name.trim() ? { display_name: form.display_name.trim() } : {}),
          ...(form.description.trim() ? { description: form.description.trim() } : {}),
          ...(form.spiffe_id.trim() ? { spiffe_id: form.spiffe_id.trim() } : {}),
        },
      }),
    );
    await router.push(orgBotLink(org.value, b.login));
  } catch (e) {
    form.error = failure(e);
  } finally {
    form.busy = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="ob-h">
    <header class="box-header head">
      <h2 id="ob-h" class="h">Bots</h2>
      <button v-if="canWrite && !making" type="button" class="btn btn-small btn-primary" @click="making = true">New bot</button>
    </header>
    <p class="intro small secondary">
      Service identities for CI and other automation. Each is a member of the organization; give it access through teams or as a collaborator.
    </p>
    <form v-if="making" class="pad stack-sm note" aria-label="New bot" @submit.prevent="make">
      <div class="field">
        <label for="nb-login">Login</label>
        <input id="nb-login" v-model="form.login" class="input mono" required maxlength="100" autocomplete="off" spellcheck="false" />
        <p class="help small secondary">Shared with users and organizations, so it must be unused by any of them.</p>
      </div>
      <div class="field">
        <label for="nb-name">Display name <span class="muted">(optional)</span></label>
        <input id="nb-name" v-model="form.display_name" class="input" maxlength="255" />
      </div>
      <div class="field">
        <label for="nb-desc">Description <span class="muted">(optional)</span></label>
        <input id="nb-desc" v-model="form.description" class="input" maxlength="2048" />
      </div>
      <div class="field">
        <label for="nb-spiffe">SPIFFE ID <span class="muted">(optional)</span></label>
        <input id="nb-spiffe" v-model="form.spiffe_id" class="input mono" maxlength="2048" placeholder="spiffe://example.org/ci" autocomplete="off" spellcheck="false" />
        <p class="help small secondary">The workload identity it is bound to.</p>
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="form.busy || !valid">Create bot</button>
        <button type="button" class="btn" @click="making = false">Cancel</button>
      </div>
      <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
    </form>
    <ErrorState v-if="bots.error" :error="bots.error" />
    <Loading v-else-if="bots.loading" />
    <p v-else-if="!bots.items.length" class="box-empty">No bots yet.</p>
    <ul v-else class="list">
      <li v-for="b in bots.items" :key="b.login" class="box-row row bot">
        <Avatar :name="b.login" :size="32" />
        <div class="grow">
          <p>
            <RouterLink :to="orgBotLink(org, b.login)" class="strong">{{ b.login }}</RouterLink>
            {{ " " }}<span v-if="b.display_name" class="secondary">{{ b.display_name }}</span>
            <span v-if="b.spiffe_id" class="tag tag-outline" :title="b.spiffe_id">SPIFFE</span>
          </p>
          <p v-if="b.description" class="small secondary ellipsis">{{ b.description }}</p>
        </div>
      </li>
    </ul>
    <LoadMore v-if="bots.next" :loading="bots.loadingMore" @more="bots.more" />
  </section>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.intro {
  margin: 0;
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.pad {
  padding: var(--space-4);
}

.note {
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
