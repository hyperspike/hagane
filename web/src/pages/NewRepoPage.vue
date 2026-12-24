<script setup lang="ts">
// A new repository: the caller's own (createUserRepository), or in one of
// their orgs where they hold org.repos.create. ?org= picks the owner, as the
// org page's and the profile's buttons do; the caller's own by default.
// ?template= starts it from a template repo's files ("Use this template").
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Visibility } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { repoLink } from "@/lib/links";
import { useLoad } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { myOrgs } from "@/lib/orgs";
import { session } from "@/lib/session";

const route = useRoute();
const router = useRouter();
const orgs = useLoad(
  () => session.user?.login,
  () => myOrgs().then((all) => all.filter((o) => o.viewer_permissions.includes("org.repos.create"))),
);
const me = computed(() => session.user?.login ?? "");
const form = reactive({
  org: "",
  name: "",
  description: "",
  visibility: "private" as Visibility,
  auto_init: true,
  default_branch: "main",
  template: typeof route.query.template === "string" ? route.query.template : "",
});
const templatePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,99}\/[A-Za-z0-9][A-Za-z0-9._-]{0,99}$/;
const templateOk = computed(() => !form.template.trim() || templatePattern.test(form.template.trim()));
watch(
  () => orgs.data,
  (list) => {
    if (!list || form.org) return;
    const want = typeof route.query.org === "string" ? route.query.org.toLowerCase() : "";
    form.org = list.find((o) => o.login.toLowerCase() === want)?.login ?? me.value;
  },
  { immediate: true },
);
const visibilities: { value: Visibility; label: string; help: string }[] = [
  { value: "public", label: "Public", help: "Anyone can see it, signed in or not." },
  { value: "limited", label: "Limited", help: "Anyone signed in can see it." },
  { value: "internal", label: "Internal", help: "Members of the enterprise can see it." },
  { value: "private", label: "Private", help: "Only people with a role on it can see it." },
];
const namePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$/;
const nameOk = computed(() => namePattern.test(form.name.trim()));
const busy = ref(false);
const error = ref("");

async function create() {
  busy.value = true;
  error.value = "";
  try {
    const body = {
      name: form.name.trim(),
      visibility: form.visibility,
      auto_init: !form.template.trim() && form.auto_init,
      ...(form.template.trim() ? { template: form.template.trim() } : {}),
      ...(form.description.trim() ? { description: form.description.trim() } : {}),
      default_branch: form.default_branch.trim() || "main",
      object_format: "sha1" as const,
    };
    const r = await callSettled(
      form.org === me.value ? api.POST("/user/repos", { body }) : api.POST("/orgs/{org}/repos", { params: { path: { org: form.org } }, body }),
    );
    await router.push(repoLink({ owner: r.owner.login, repo: r.name }));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page new-repo">
    <h1 class="h">New repository</h1>
    <ErrorState v-if="orgs.error" :error="orgs.error" />
    <Loading v-else-if="orgs.loading || session.user === undefined" />
    <form v-else class="form box" @submit.prevent="create">
      <div class="field-row">
        <div class="field">
          <label for="nr-org">Owner</label>
          <select id="nr-org" v-model="form.org" class="input" aria-describedby="nr-org-help">
            <option :value="me">{{ me }} (you)</option>
            <optgroup v-if="orgs.data?.length" label="Organizations">
              <option v-for="o in orgs.data" :key="o.id" :value="o.login">{{ o.login }}</option>
            </optgroup>
          </select>
        </div>
        <span class="slash" aria-hidden="true">/</span>
        <div class="field grow">
          <label for="nr-name">Name</label>
          <input id="nr-name" v-model="form.name" class="input" required autocomplete="off" spellcheck="false" aria-describedby="nr-name-help" />
        </div>
      </div>
      <span id="nr-name-help" class="help" :class="{ 'text-danger': form.name && !nameOk }">
        Letters, digits, dots, dashes and underscores; up to 100, starting with a letter or digit.
      </span>
      <span id="nr-org-help" class="help">
        <template v-if="form.org === me">Yours: you administer it, and give others a role on it as collaborators.</template>
        <template v-else>{{ form.org }}'s: its teams and owners have access as the organization says.</template>
      </span>
      <div class="field">
        <label for="nr-desc">Description <span class="muted">(optional)</span></label>
        <input id="nr-desc" v-model="form.description" class="input" maxlength="2048" />
      </div>
      <fieldset class="field">
        <legend class="label">Visibility</legend>
        <label v-for="v in visibilities" :key="v.value" class="choice">
          <input v-model="form.visibility" type="radio" name="nr-vis" :value="v.value" />
          <span><strong>{{ v.label }}</strong> <span class="help">{{ v.help }}</span></span>
        </label>
      </fieldset>
      <div class="field">
        <label for="nr-template">Template <span class="muted">(optional)</span></label>
        <input
          id="nr-template"
          v-model="form.template"
          class="input"
          placeholder="owner/name"
          autocomplete="off"
          spellcheck="false"
          aria-describedby="nr-template-help"
          :aria-invalid="templateOk ? undefined : 'true'"
        />
        <span id="nr-template-help" class="help" :class="{ 'text-danger': !templateOk }">
          A template repository to start from: its default branch's files become the first commit, without its history.
        </span>
      </div>
      <label v-if="!form.template.trim()" class="choice">
        <input v-model="form.auto_init" type="checkbox" />
        <span><strong>Start with a README</strong> <span class="help">So it can be cloned right away.</span></span>
      </label>
      <div class="field">
        <label for="nr-branch">Default branch</label>
        <input id="nr-branch" v-model="form.default_branch" class="input" autocomplete="off" spellcheck="false" />
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !nameOk || !templateOk || !form.org">Create repository</button>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </div>
    </form>
  </div>
</template>

<style scoped>
.new-repo {
  max-width: 720px;
  display: flex;
  flex-direction: column;
  gap: var(--space-4);
}

.h {
  font-size: var(--font-size-h2);
}

.form {
  padding: var(--space-4);
}

.slash {
  align-self: flex-end;
  padding-bottom: 6px;
  font-size: var(--font-size-h3);
}

.grow {
  flex: 1;
}
</style>
