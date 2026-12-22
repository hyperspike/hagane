<script setup lang="ts">
// Enterprise settings › Roles › one role (or a new one). A built-in role
// is shown, not changed. A custom role's level and name are fixed once
// made; its description, permissions and (for an org role) the repository
// role it gives can change.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { useEnterprise } from "@/lib/enterprise";
import { param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { grouped, offered, permWords } from "@/lib/rolePerms";

const route = useRoute();
const router = useRouter();
const { slug, can } = useEnterprise();
const isNew = computed(() => route.name === "enterprise-role-new");
const level = computed(() => param(route.params.level) as "repo" | "org" | "team" | "enterprise");
const name = computed(() => param(route.params.role));
const all = useLoad(slug, () => call(api.GET("/enterprises/{enterprise}/roles", { params: { path: { enterprise: slug.value }, query: { limit: 100 } } })));
const role = computed(() => (isNew.value ? null : (all.data?.items.find((r) => r.level === level.value && r.name === name.value) ?? null)));
const missing = computed(() => !isNew.value && !!all.data && !role.value);
const editable = computed(() => can("enterprise.roles.write") && (isNew.value || !role.value?.builtin));

const form = reactive({ level: "repo" as "repo" | "org", name: "", description: "", permissions: [] as string[], repo_role: "" });
watch(
  role,
  (r) => {
    if (r) Object.assign(form, { ...(r.level === "repo" || r.level === "org" ? { level: r.level } : {}), name: r.name, description: r.description, permissions: [...r.permissions], repo_role: r.repo_role ?? "" });
  },
  { immediate: true },
);
const formLevel = computed(() => (isNew.value ? form.level : level.value));
const choices = computed(() => {
  const l = formLevel.value;
  if (!editable.value) return grouped([...(role.value?.permissions ?? [])].sort());
  return l === "repo" || l === "org" ? grouped(offered(all.data?.items ?? [], l)) : [];
});
const repoRoles = computed(() => (all.data?.items ?? []).filter((r) => r.level === "repo").map((r) => r.name));
const has = (p: string) => form.permissions.includes(p);
function toggleGroup(ps: string[], on: boolean) {
  form.permissions = on ? [...new Set([...form.permissions, ...ps])] : form.permissions.filter((p) => !ps.includes(p));
}

const busy = ref(false);
const error = ref("");
const saved = ref(false);
const listLink = computed(() => ({ name: "enterprise-roles", params: { enterprise: slug.value } }));
async function save() {
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    if (isNew.value) {
      const r = await call(
        api.POST("/enterprises/{enterprise}/roles", {
          params: { path: { enterprise: slug.value } },
          body: {
            level: form.level,
            name: form.name.trim(),
            permissions: form.permissions,
            ...(form.description.trim() ? { description: form.description.trim() } : {}),
            ...(form.level === "org" && form.repo_role ? { repo_role: form.repo_role } : {}),
          },
        }),
      );
      await router.replace({ name: "enterprise-role", params: { enterprise: slug.value, level: r.level, role: r.name } });
      all.data = await call(api.GET("/enterprises/{enterprise}/roles", { params: { path: { enterprise: slug.value }, query: { limit: 100 } } }));
    } else {
      const r = await call(
        api.PATCH("/enterprises/{enterprise}/roles/{level}/{role}", {
          params: { path: { enterprise: slug.value, level: level.value, role: name.value } },
          body: { description: form.description.trim(), permissions: form.permissions, ...(level.value === "org" ? { repo_role: form.repo_role } : {}) },
        }),
      );
      if (all.data) all.data.items = all.data.items.map((x) => (x.level === r.level && x.name === r.name ? r : x));
    }
    saved.value = true;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
async function remove() {
  if (!confirm(`Delete the ${level.value} role ${name.value}? Everyone holding it loses what it gives.`)) return;
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/enterprises/{enterprise}/roles/{level}/{role}", { params: { path: { enterprise: slug.value, level: level.value, role: name.value } } }));
    await router.push(listLink.value);
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const valid = computed(() => form.permissions.length > 0 && (!isNew.value || /^[a-z0-9][a-z0-9_-]{0,62}$/.test(form.name.trim())));
</script>

<template>
  <div class="stack">
    <p class="back"><RouterLink :to="listLink" class="small"><Icon name="arrow-left" :size="12" /> Roles</RouterLink></p>
    <ErrorState v-if="all.error" :error="all.error" />
    <Loading v-else-if="!all.data" />
    <p v-else-if="missing" class="box box-empty">No {{ level }} role named {{ name }}.</p>
    <form v-else class="box" :aria-labelledby="'erl-h'" @submit.prevent="save">
      <h2 id="erl-h" class="box-header hh">
        <template v-if="isNew">New role</template>
        <template v-else>
          <span class="mono">{{ name }}</span> <span class="secondary normal">{{ level }} role</span>
          {{ " " }}<span v-if="role?.builtin" class="tag tag-outline">Built-in</span>
        </template>
      </h2>
      <fieldset class="pad stack-sm plain" :disabled="!editable || busy">
        <div v-if="isNew" class="two">
          <div class="field">
            <label for="erl-level">Level</label>
            <select id="erl-level" v-model="form.level" class="input" @change="form.permissions = []">
              <option value="repo">Repository</option>
              <option value="org">Organization</option>
            </select>
          </div>
          <div class="field">
            <label for="erl-name">Name</label>
            <input id="erl-name" v-model="form.name" class="input mono" required maxlength="63" pattern="[a-z0-9][a-z0-9_\-]*" autocomplete="off" spellcheck="false" placeholder="triage" />
          </div>
        </div>
        <div v-if="editable || form.description" class="field">
          <label for="erl-desc">Description</label>
          <input id="erl-desc" v-model="form.description" class="input" maxlength="2048" />
        </div>
        <div v-if="formLevel === 'org' && (editable || form.repo_role)" class="field">
          <label for="erl-repo">Repository role on every repository <span class="muted">(optional)</span></label>
          <select id="erl-repo" v-model="form.repo_role" class="input narrow-input">
            <option value="">None</option>
            <option v-for="r in repoRoles" :key="r" :value="r">{{ r }}</option>
          </select>
        </div>
        <div class="field">
          <span class="label">Permissions <span class="muted small">({{ form.permissions.length }})</span></span>
          <div class="perms">
            <fieldset v-for="[g, ps] in choices" :key="g" class="group">
              <legend class="small strong">
                {{ g }}
                <template v-if="editable">
                  <button type="button" class="link-button small" @click="toggleGroup(ps, !ps.every(has))">{{ ps.every(has) ? "none" : "all" }}</button>
                </template>
              </legend>
              <label v-for="p in ps" :key="p" class="choice small" :title="p">
                <input v-model="form.permissions" type="checkbox" :value="p" />
                <span class="mono">{{ permWords(p) }}</span>
              </label>
            </fieldset>
          </div>
        </div>
        <div v-if="editable" class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="!valid">{{ isNew ? "Create role" : "Save" }}</button>
          <span v-if="saved" class="small text-success" role="status">Saved.</span>
          <span class="spacer" />
          <button v-if="!isNew" type="button" class="btn btn-danger" @click="remove"><Icon name="trash" />Delete role</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.back {
  margin: 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.normal {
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

.two {
  display: grid;
  grid-template-columns: 1fr 2fr;
  gap: var(--space-3);
}

.narrow-input {
  max-width: 240px;
}

.label {
  font-weight: var(--font-weight-semibold);
}

.perms {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(220px, 1fr));
  gap: var(--space-3);
  margin-top: var(--space-2);
}

.group {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-default);
}

.group legend {
  padding: 0 var(--space-1);
  text-transform: capitalize;
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}

.link-button {
  margin-left: var(--space-1);
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  text-transform: none;
  cursor: pointer;
}

.spacer {
  flex: 1;
}
</style>
