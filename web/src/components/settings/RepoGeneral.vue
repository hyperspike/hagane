<script setup lang="ts">
// Name, description, topics, visibility, default branch, and whether it's
// a template others can start a repo from.
import { computed, reactive, ref, watch } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import type { Repository, UpdateRepository } from "@/api/types";
import { call } from "@/lib/load";
import { failure, updateRepo } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef, repo } = useRepo();
const router = useRouter();
const form = reactive({ name: "", description: "", topics: "", visibility: "private" as Repository["visibility"], default_branch: "", is_template: false });
// The form follows the repo as loaded, but a reload of it (the layout
// refetches) never overwrites what has been typed and not saved.
let shown = { ...form };
function reset(r: Repository) {
  const dirty = (Object.keys(form) as (keyof typeof form)[]).some((k) => form[k] !== shown[k]);
  if (dirty) return;
  Object.assign(form, {
    name: r.name,
    description: r.description ?? "",
    topics: (r.topics ?? []).join(" "),
    visibility: r.visibility,
    default_branch: r.default_branch,
    is_template: r.is_template,
  });
  shown = { ...form };
}
watch(() => repo.data, (r) => r && reset(r), { immediate: true });

const branches = ref<string[]>([]);
void call(api.GET("/repos/{owner}/{repo}/branches", { params: { path: repoRef.value, query: { limit: 100 } } }))
  .then((p) => (branches.value = p.items.map((b) => b.name)))
  .catch(() => (branches.value = [repo.data!.default_branch]));

const visibilities: { value: Repository["visibility"]; label: string; help: string }[] = [
  { value: "public", label: "Public", help: "Anyone can see it, signed in or not." },
  { value: "limited", label: "Limited", help: "Anyone signed in can see it." },
  { value: "internal", label: "Internal", help: "Members of the enterprise can see it." },
  { value: "private", label: "Private", help: "Only people with a role on it can see it." },
];

const topicList = computed(() => form.topics.toLowerCase().split(/[\s,]+/).filter(Boolean));
const busy = ref(false);
const status = ref("");
const error = ref("");

async function save() {
  const r = repo.data!;
  const body: UpdateRepository = {};
  if (form.name !== r.name) body.name = form.name;
  if (form.description !== (r.description ?? "")) body.description = form.description;
  if (form.visibility !== r.visibility) body.visibility = form.visibility;
  if (form.default_branch !== r.default_branch) body.default_branch = form.default_branch;
  if (form.is_template !== r.is_template) body.is_template = form.is_template;
  const topicsChanged = topicList.value.join(" ") !== (r.topics ?? []).join(" ");
  if (!Object.keys(body).length && !topicsChanged) {
    status.value = "Nothing to save.";
    return;
  }
  busy.value = true;
  status.value = error.value = "";
  try {
    let next = r;
    if (Object.keys(body).length) next = await updateRepo(repoRef.value, body);
    const at = { owner: next.owner.login, repo: next.name };
    if (topicsChanged) {
      const t = await call(api.PUT("/repos/{owner}/{repo}/topics", { params: { path: at }, body: { topics: topicList.value } }));
      next = { ...next, topics: t.topics };
    }
    shown = { ...form };
    repo.data = { ...next, viewer_permissions: r.viewer_permissions ?? [] };
    status.value = "Saved.";
    if (next.name !== r.name) await router.replace({ name: "settings", params: at });
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="general-h">
    <header class="box-header"><h2 id="general-h" class="h-section">General</h2></header>
    <form class="form" @submit.prevent="save">
      <div class="field">
        <label for="s-name">Name</label>
        <input id="s-name" v-model.trim="form.name" class="input" required maxlength="100" pattern="[A-Za-z0-9][A-Za-z0-9._\-]*" autocomplete="off" spellcheck="false" />
        <span class="help">Renaming changes its URLs; git remotes using the old name stop working.</span>
      </div>
      <div class="field">
        <label for="s-desc">Description</label>
        <textarea id="s-desc" v-model="form.description" class="input" maxlength="2048" rows="2" />
      </div>
      <div class="field">
        <label for="s-topics">Topics</label>
        <input id="s-topics" v-model="form.topics" class="input" aria-describedby="s-topics-help" autocomplete="off" spellcheck="false" />
        <span id="s-topics-help" class="help">Separated by spaces: lowercase letters, digits, dots and dashes; up to 25.</span>
      </div>
      <fieldset class="field">
        <legend class="label">Visibility</legend>
        <label v-for="v in visibilities" :key="v.value" class="choice">
          <input v-model="form.visibility" type="radio" name="visibility" :value="v.value" />
          <span><span class="strong">{{ v.label }}</span><span class="help">{{ v.help }}</span></span>
        </label>
      </fieldset>
      <div class="field">
        <label for="s-branch">Default branch</label>
        <select id="s-branch" v-model="form.default_branch" class="input">
          <option v-for="b in branches.length ? branches : [form.default_branch]" :key="b" :value="b">{{ b }}</option>
        </select>
      </div>
      <label class="choice">
        <input v-model="form.is_template" type="checkbox" />
        <span>
          <span class="strong">Template repository</span>
          <span class="help">Anyone who can read it can start a repository with its default branch's files, not its history.</span>
        </span>
      </label>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy">{{ busy ? "Saving…" : "Save" }}</button>
        <span v-if="status" class="text-success" role="status">{{ status }}</span>
        <span v-if="error" class="text-danger" role="alert">{{ error }}</span>
      </div>
    </form>
  </section>
</template>
