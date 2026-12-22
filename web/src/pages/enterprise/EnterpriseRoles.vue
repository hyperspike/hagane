<script setup lang="ts">
// Enterprise settings › Roles: the built-in roles at each level, and the
// enterprise's own repository and organization roles.
import { computed } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";

const { slug, can } = useEnterprise();
const roles = useLoad(slug, () => call(api.GET("/enterprises/{enterprise}/roles", { params: { path: { enterprise: slug.value }, query: { limit: 100 } } })));
const LEVELS = [
  { level: "repo", label: "Repository roles", help: "Held on a repository, by a collaborator or a team." },
  { level: "org", label: "Organization roles", help: "Held in an organization; one can also give a repository role on all of its repositories." },
  { level: "team", label: "Team roles", help: "Held in a team." },
  { level: "enterprise", label: "Enterprise roles", help: "Held in the enterprise." },
] as const;
const byLevel = computed(() => LEVELS.map((l) => ({ ...l, roles: (roles.data?.items ?? []).filter((r) => r.level === l.level) })));
const link = (level: string, role: string) => ({ name: "enterprise-role", params: { enterprise: slug.value, level, role } });
</script>

<template>
  <div class="stack">
    <div class="head">
      <div>
        <h2 class="h">Roles</h2>
        <p class="secondary small intro">What each role may do. The built-in roles are fixed; the enterprise can add its own repository and organization roles.</p>
      </div>
      <RouterLink v-if="can('enterprise.roles.write')" :to="{ name: 'enterprise-role-new', params: { enterprise: slug } }" class="btn btn-primary"><Icon name="plus" />New role</RouterLink>
    </div>
    <ErrorState v-if="roles.error" :error="roles.error" />
    <Loading v-else-if="!roles.data" />
    <template v-else>
      <section v-for="l in byLevel" :key="l.level" class="box" :aria-labelledby="`er-${l.level}`">
        <div class="box-header">
          <h3 :id="`er-${l.level}`" class="hh">{{ l.label }}</h3>
          <p class="small secondary sub">{{ l.help }}</p>
        </div>
        <ul class="list">
          <li v-for="r in l.roles" :key="r.name" class="row">
            <div class="grow">
              <RouterLink :to="link(r.level, r.name)" class="strong mono">{{ r.name }}</RouterLink>
              {{ " " }}<span v-if="r.builtin" class="tag tag-outline">Built-in</span>
              <p v-if="r.description" class="small secondary">{{ r.description }}</p>
              <p v-if="r.repo_role" class="small secondary">Gives <span class="mono">{{ r.repo_role }}</span> on every repository.</p>
            </div>
            <span class="small secondary">{{ r.permissions.length }} {{ r.permissions.length === 1 ? "permission" : "permissions" }}</span>
          </li>
        </ul>
      </section>
    </template>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro,
.sub {
  margin: var(--space-1) 0 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-2) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
