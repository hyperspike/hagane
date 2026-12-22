<script setup lang="ts">
// Org settings › Teams: the org's teams as a tree, and making one.
import { computed, reactive, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Team } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { plural } from "@/lib/format";
import { orgTeamLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { teamTree } from "@/lib/teams";

const { login: org, can } = useOrg();
const router = useRouter();
async function allTeams(): Promise<Team[]> {
  const out: Team[] = [];
  let cursor: string | undefined;
  for (let i = 0; i < 20; i++) {
    const p = await call(api.GET("/orgs/{org}/teams", { params: { path: { org: org.value }, query: { limit: 100, ...(cursor ? { cursor } : {}) } } }));
    out.push(...p.items);
    cursor = p.next_cursor ?? undefined;
    if (!cursor) break;
  }
  return out;
}
const teams = useLoad(org, allTeams);
const tree = computed(() => teamTree(teams.data ?? []));
const canWrite = computed(() => can("org.teams.write"));

const making = ref(false);
const form = reactive({ name: "", description: "", parent: "", busy: false, error: "" });
async function make() {
  form.busy = true;
  form.error = "";
  try {
    const t = await call(
      api.POST("/orgs/{org}/teams", {
        params: { path: { org: org.value } },
        body: { name: form.name.trim(), ...(form.description.trim() ? { description: form.description.trim() } : {}), ...(form.parent ? { parent: form.parent } : {}) },
      }),
    );
    await router.push(orgTeamLink(org.value, t.slug));
  } catch (e) {
    form.error = failure(e);
  } finally {
    form.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <section class="box" aria-labelledby="ot-h">
      <header class="box-header head">
        <h2 id="ot-h" class="h">Teams</h2>
        <button v-if="canWrite && !making" type="button" class="btn btn-small btn-primary" @click="making = true">New team</button>
      </header>
      <form v-if="making" class="pad stack-sm new" aria-label="New team" @submit.prevent="make">
        <div class="field">
          <label for="nt-name">Name</label>
          <input id="nt-name" v-model="form.name" class="input" required maxlength="100" autocomplete="off" />
        </div>
        <div class="field">
          <label for="nt-desc">Description <span class="muted">(optional)</span></label>
          <input id="nt-desc" v-model="form.description" class="input" maxlength="2048" />
        </div>
        <div class="field">
          <label for="nt-parent">Under</label>
          <select id="nt-parent" v-model="form.parent" class="input">
            <option value="">No parent team</option>
            <option v-for="x in tree" :key="x.team.slug" :value="x.team.slug">{{ "  ".repeat(x.depth) }}{{ x.team.name }}</option>
          </select>
          <p class="help small secondary">Members of a team hold the repository roles of the teams above it.</p>
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="form.busy || !form.name.trim()">Create team</button>
          <button type="button" class="btn" @click="making = false">Cancel</button>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
      </form>
      <ErrorState v-if="teams.error" :error="teams.error" />
      <Loading v-else-if="!teams.data" />
      <p v-else-if="!tree.length" class="box-empty">No teams yet.</p>
      <ul v-else class="list">
        <li v-for="x in tree" :key="x.team.slug" class="box-row team" :style="{ paddingLeft: `calc(var(--space-4) + ${x.depth} * var(--space-5))` }">
          <Icon :name="x.depth ? 'chevron-right' : 'people'" class="muted" />
          <div class="main">
            <p>
              <RouterLink :to="orgTeamLink(org, x.team.slug)" class="strong">{{ x.team.name }}</RouterLink>
              {{ " " }}<span class="muted mono small">@{{ org }}/{{ x.team.slug }}</span>
              <span v-if="x.team.idp_group" class="tag tag-outline" :title="`Members come from ${x.team.idp_group.display_name}`">IdP group</span>
            </p>
            <p v-if="x.team.description" class="small secondary ellipsis">{{ x.team.description }}</p>
          </div>
          <span class="small secondary">{{ plural(x.team.members_count, "member") }}</span>
        </li>
      </ul>
    </section>
  </div>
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

.pad {
  padding: var(--space-4);
}

.new {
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

.team {
  gap: var(--space-3);
}

.main {
  flex: 1;
  min-width: 0;
}

.main p {
  margin: 0;
}
</style>
