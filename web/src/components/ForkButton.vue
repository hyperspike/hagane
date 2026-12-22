<script setup lang="ts">
// Fork: copies the repo into your own namespace or one of your orgs (where
// you may create repos), under its name or another, with only the default
// branch unless you ask for all. The fork's git data copies in the
// background.
import { computed, reactive, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Organization, Repository } from "@/api/types";
import Icon from "@/components/Icon.vue";
import { repoLink } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { myOrgs } from "@/lib/orgs";
import { session } from "@/lib/session";

const props = defineProps<{ repo: Repository }>();
const router = useRouter();
const open = ref(false);
const orgs = ref<Organization[] | null>(null);
const form = reactive({ org: "", name: "", defaultOnly: true, busy: false, error: "" });
const me = computed(() => session.user?.login ?? "");
// Yours first, then the orgs: logins, which share one namespace.
const targets = computed(() => [
  ...(me.value ? [me.value] : []),
  ...(orgs.value ?? []).filter((o) => o.viewer_permissions.includes("org.repos.create")).map((o) => o.login),
]);
watch(open, async (o) => {
  if (!o) return;
  Object.assign(form, { name: props.repo.name, defaultOnly: true, error: "" });
  if (!orgs.value) {
    try {
      orgs.value = await myOrgs();
    } catch (e) {
      form.error = failure(e);
      orgs.value = [];
    }
  }
  form.org = targets.value.find((t) => t !== props.repo.owner.login) ?? targets.value[0] ?? "";
});
const same = computed(() => form.org === props.repo.owner.login && form.name.trim() === props.repo.name);
async function fork() {
  form.busy = true;
  form.error = "";
  try {
    const r = await call(
      api.POST("/repos/{owner}/{repo}/forks", {
        params: { path: { owner: props.repo.owner.login, repo: props.repo.name } },
        body: { ...(form.org === me.value ? {} : { organization: form.org }), name: form.name.trim(), default_branch_only: form.defaultOnly },
      }),
    );
    open.value = false;
    await router.push(repoLink({ owner: r.owner.login, repo: r.name }));
  } catch (e) {
    form.error = failure(e);
  } finally {
    form.busy = false;
  }
}
const esc = (e: KeyboardEvent) => e.key === "Escape" && (open.value = false);
</script>

<template>
  <div class="fork" @keydown="esc">
    <button type="button" class="btn btn-small" :aria-expanded="open" aria-controls="fork-pop" @click="open = !open"><Icon name="repo-forked" />Fork</button>
    <form v-if="open" id="fork-pop" class="pop" aria-label="Fork this repository" @submit.prevent="fork">
      <p class="strong">Fork {{ repo.full_name }}</p>
      <p v-if="orgs && !targets.length" class="small secondary">You can't create repositories anywhere.</p>
      <template v-else-if="orgs">
        <div class="field">
          <label for="fk-org">Into</label>
          <select id="fk-org" v-model="form.org" class="input">
            <option v-for="t in targets" :key="t" :value="t">{{ t === me ? `${t} (you)` : t }}</option>
          </select>
        </div>
        <div class="field">
          <label for="fk-name">Name</label>
          <input id="fk-name" v-model="form.name" class="input" required maxlength="100" autocomplete="off" spellcheck="false" />
        </div>
        <label class="choice">
          <input v-model="form.defaultOnly" type="checkbox" />
          <span><span>Only <span class="mono">{{ repo.default_branch }}</span></span></span>
        </label>
        <p v-if="same" class="small text-danger">That is this repository: choose another owner or name.</p>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary btn-small" :disabled="form.busy || !form.org || !form.name.trim() || same">{{ form.busy ? "Forking…" : "Fork" }}</button>
          <button type="button" class="btn btn-small" @click="open = false">Cancel</button>
        </div>
      </template>
      <p v-else class="small muted">Loading where you can fork to…</p>
      <p v-if="form.error" class="small text-danger" role="alert">{{ form.error }}</p>
    </form>
  </div>
</template>

<style scoped>
.fork {
  position: relative;
}

.pop {
  position: absolute;
  top: calc(100% + 4px);
  right: 0;
  z-index: 20;
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  width: min(320px, 90vw);
  padding: var(--space-3);
  background: var(--color-surface-box-body);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  box-shadow: var(--shadow-popover);
}

.pop p {
  margin: 0;
}
</style>
