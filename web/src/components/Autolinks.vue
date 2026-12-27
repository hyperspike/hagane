<script setup lang="ts">
// Autolinks (D11): a prefix and a URL, so PROJ-123 in a body links to
// Jira or any tracker. A repository's (repo set) or an organization's.
import { computed, reactive, ref } from "vue";
import { api } from "@/api/client";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ org?: string; repo?: { owner: string; repo: string }; canWrite: boolean }>();
const bump = ref(0);
const list = useLoad(
  () => [props.org, props.repo?.owner, props.repo?.repo, bump.value],
  () =>
    props.repo
      ? call(api.GET("/repos/{owner}/{repo}/autolinks", { params: { path: props.repo } }))
      : call(api.GET("/orgs/{org}/autolinks", { params: { path: { org: props.org! } } })),
);
const form = reactive({ prefix: "", url: "", alnum: true });
const busy = ref(false);
const error = ref("");
const example = computed(() => (form.prefix && form.url.includes("<num>") ? form.url.replace("<num>", "123") : ""));
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    bump.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const add = () =>
  act(async () => {
    const body = { key_prefix: form.prefix.trim(), url_template: form.url.trim(), is_alphanumeric: form.alnum };
    if (props.repo) await call(api.POST("/repos/{owner}/{repo}/autolinks", { params: { path: props.repo }, body }));
    else await call(api.POST("/orgs/{org}/autolinks", { params: { path: { org: props.org! } }, body }));
    Object.assign(form, { prefix: "", url: "" });
  });
const remove = (id: string) =>
  act(() =>
    props.repo
      ? call(api.DELETE("/repos/{owner}/{repo}/autolinks/{autolink_id}", { params: { path: { ...props.repo, autolink_id: id } } }))
      : call(api.DELETE("/orgs/{org}/autolinks/{autolink_id}", { params: { path: { org: props.org!, autolink_id: id } } })),
  );
</script>

<template>
  <section class="box" aria-labelledby="al-h">
    <header class="box-header"><h2 id="al-h" class="h-section">Autolinks</h2></header>
    <p class="box-row small secondary">
      A reference such as PROJ-123 in an issue, pull request or comment links to your tracker.
      <template v-if="repo">The organization's autolinks apply here too.</template>
      <template v-else>They apply in every repository of the organization, after a repository's own for the same prefix.</template>
    </p>
    <p v-if="list.error" class="box-row text-danger" role="alert">{{ failure(list.error) }}</p>
    <p v-else-if="!list.data" class="box-row muted">Loading…</p>
    <ul v-else-if="list.data.items.length" class="list">
      <li v-for="a in list.data.items" :key="a.id" class="box-row">
        <span class="mono">{{ a.key_prefix }}</span>
        <span class="grow mono small secondary">{{ a.url_template }}</span>
        <span v-if="!a.is_alphanumeric" class="tag tag-outline">Digits only</span>
        <button v-if="canWrite" type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(a.id)">Delete</button>
      </li>
    </ul>
    <form v-if="canWrite" class="box-row form" @submit.prevent="add">
      <label class="field">Prefix <input v-model="form.prefix" class="input mono" required maxlength="32" placeholder="PROJ-" /></label>
      <label class="field grow">URL, with &lt;num&gt; for the reference
        <input v-model="form.url" class="input mono" required placeholder="https://example.atlassian.net/browse/PROJ-<num>" />
      </label>
      <label class="check"><input v-model="form.alnum" type="checkbox" /> Letters too, not only digits</label>
      <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !form.prefix.trim() || !form.url.includes('<num>')">Add autolink</button>
      <span v-if="example" class="small muted">{{ form.prefix }}123 links to {{ example }}</span>
    </form>
    <p v-if="error" class="box-row text-danger" role="alert">{{ error }}</p>
  </section>
</template>

<style scoped>
.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.grow {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}

.form {
  flex-wrap: wrap;
  gap: var(--space-2);
  align-items: flex-end;
}
</style>
