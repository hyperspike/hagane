<script setup lang="ts">
// Org settings › Agents: the org's agents, each acting for a human and
// never able to do more than they can; and making one of your own.
import { computed, reactive, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { AgentRepository } from "@/api/types";
import AgentRepos from "@/components/AgentRepos.vue";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { plural } from "@/lib/format";
import { orgAgentLink, ownerLink } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { usePaged } from "@/lib/paged";
import { session } from "@/lib/session";

const { login: org, can } = useOrg();
const router = useRouter();
const canCreate = computed(() => can("org.agents.create") && session.user?.kind === "user");
const agents = usePaged(
  () => org.value,
  (cursor) => call(api.GET("/orgs/{org}/agents", { params: { path: { org: org.value }, query: { limit: 50, ...(cursor ? { cursor } : {}) } } })),
);
const making = ref(false);
const form = reactive({ login: "", display_name: "", description: "", repositories: [] as AgentRepository[], busy: false, error: "" });
const valid = computed(() => /^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$/.test(form.login));
async function make() {
  form.busy = true;
  form.error = "";
  try {
    const repos = form.repositories.filter((r) => r.repository.trim()).map((r) => ({ repository: r.repository.trim(), role: r.role }));
    const a = await call(
      api.POST("/orgs/{org}/agents", {
        params: { path: { org: org.value } },
        body: {
          login: form.login,
          ...(form.display_name.trim() ? { display_name: form.display_name.trim() } : {}),
          ...(form.description.trim() ? { description: form.description.trim() } : {}),
          ...(repos.length ? { repositories: repos } : {}),
        },
      }),
    );
    await router.push(orgAgentLink(org.value, a.login));
  } catch (e) {
    form.error = failure(e);
  } finally {
    form.busy = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="oa-h">
    <header class="box-header head">
      <h2 id="oa-h" class="h">Agents</h2>
      <button v-if="canCreate && !making" type="button" class="btn btn-small btn-primary" @click="making = true">New agent</button>
    </header>
    <p class="intro small secondary">
      An agent acts for the person who made it, on the repositories they give it, and can never do more than they can. Some of its actions wait for
      their approval.
    </p>
    <form v-if="making" class="pad stack-sm note" aria-label="New agent" @submit.prevent="make">
      <div class="field">
        <label for="na-login">Login</label>
        <input id="na-login" v-model="form.login" class="input mono" required maxlength="100" autocomplete="off" spellcheck="false" />
      </div>
      <div class="field">
        <label for="na-name">Display name <span class="muted">(optional)</span></label>
        <input id="na-name" v-model="form.display_name" class="input" maxlength="255" />
      </div>
      <div class="field">
        <label for="na-desc">Description <span class="muted">(optional)</span></label>
        <input id="na-desc" v-model="form.description" class="input" maxlength="2048" />
      </div>
      <div class="field">
        <span class="label">Repositories</span>
        <AgentRepos v-model="form.repositories" />
        <p class="help small secondary">It works only on these, with at most your own role on each. You can add them later.</p>
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="form.busy || !valid">Create agent</button>
        <button type="button" class="btn" @click="making = false">Cancel</button>
      </div>
      <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
    </form>
    <ErrorState v-if="agents.error" :error="agents.error" />
    <Loading v-else-if="agents.loading" />
    <p v-else-if="!agents.items.length" class="box-empty">No agents yet.</p>
    <ul v-else class="list">
      <li v-for="a in agents.items" :key="a.login" class="box-row row agent">
        <Avatar :name="a.login" :size="32" />
        <div class="grow">
          <p>
            <RouterLink :to="orgAgentLink(org, a.login)" class="strong">{{ a.login }}</RouterLink>
            {{ " " }}<span v-if="a.display_name" class="secondary">{{ a.display_name }}</span>
            <span v-if="a.on_behalf_of === session.user?.login" class="tag tag-outline">Yours</span>
          </p>
          <p class="small secondary">
            For <RouterLink :to="ownerLink(a.on_behalf_of)">{{ a.on_behalf_of }}</RouterLink> · {{ plural(a.repositories.length, "repository", "repositories") }}
          </p>
        </div>
      </li>
    </ul>
    <LoadMore v-if="agents.next" :loading="agents.loadingMore" @more="agents.more" />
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

.label {
  font-weight: var(--font-weight-semibold);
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
