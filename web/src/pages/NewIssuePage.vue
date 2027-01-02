<script setup lang="ts">
// Open an issue: from one of the repo's templates when it has any, else a
// title and a Markdown body. A template's labels and assignees are set by
// the server; others are set on the issue's page by those who triage. It can
// be opened as confidential, which is how an outsider reports a security hole.
// Whoever opens one may give it a type, a template's to start with; those
// who triage may give its fields' values too.
import { computed, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import MarkdownInput from "@/components/MarkdownInput.vue";
import TemplateFields from "@/components/issues/TemplateFields.vue";
import { compose, missing, start, type Answer } from "@/lib/issueForm";
import { blobLink, issueLink } from "@/lib/links";
import { ApiError, call, useLoad } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { fieldsFor, parsed } from "@/lib/planning";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const title = ref("");
const body = ref("");
const confidential = ref(false);
const answers = ref<Answer[]>([]);
const typeName = ref("");
const values = ref<Record<string, string>>({});
const busy = ref(false);
const error = ref("");
const allowed = computed(() => !!repo.data?.viewer_permissions?.includes("repo.issues.create") && !repo.data.archived);
const refused = new ApiError(403, { title: "You can't open issues here", detail: "" });

// Without them (an error, or no reading of files) there is the blank form.
const found = useLoad(repoRef, () => call(api.GET("/repos/{owner}/{repo}/templates", { params: { path: repoRef.value, query: { render: "html" } } })));
const chosen = computed(() => found.data?.issues.find((t) => t.file === route.query.template && !t.error));
const choosing = computed(() => !chosen.value && route.query.blank === undefined && !!found.data && found.data.issues.length + found.data.contact_links.length > 0);
const triage = computed(() => !!repo.data?.viewer_permissions?.includes("repo.issues.triage"));
const types = useLoad(repoRef, () => call(api.GET("/repos/{owner}/{repo}/issue-types", { params: { path: repoRef.value } })));
const fields = useLoad(repoRef, () => call(api.GET("/repos/{owner}/{repo}/issue-fields", { params: { path: repoRef.value } })));
const usable = computed(() => (types.data?.items ?? []).filter((t) => t.is_enabled));
const chosenType = computed(() => usable.value.find((t) => t.name === typeName.value));
const ownFields = computed(() => (triage.value ? fieldsFor(fields.data?.items ?? [], chosenType.value) : []));
function fieldValues() {
  return ownFields.value.filter((f) => values.value[f.id]?.trim()).map((f) => ({ field: f.id, value: f.data_type === "single_select" ? values.value[f.id]! : parsed(f, values.value[f.id]!) }));
}
watch(
  chosen,
  (t) => {
    title.value = t?.title ?? "";
    body.value = t?.body ?? "";
    answers.value = (t?.fields ?? []).map(start);
    typeName.value = t?.type ?? "";
    error.value = "";
  },
  { immediate: true },
);

async function create() {
  const t = chosen.value;
  const gap = t?.fields && missing(t.fields, answers.value);
  if (gap) return void (error.value = `“${gap}” needs an answer.`);
  const text = t?.fields ? compose(t.fields, answers.value) : body.value;
  busy.value = true;
  error.value = "";
  try {
    const i = await callSettled(
      api.POST("/repos/{owner}/{repo}/issues", {
        params: { path: repoRef.value },
        body: {
          title: title.value.trim(),
          ...(text.trim() ? { body: text } : {}),
          ...(t ? { template: t.file } : {}),
          ...(confidential.value ? { confidential: true } : {}),
          ...(chosenType.value ? { type: chosenType.value.name } : {}),
          ...(fieldValues().length ? { issue_field_values: fieldValues() } : {}),
        },
      }),
    );
    await router.push(issueLink(repoRef.value, i.number));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page new-issue">
    <ErrorState v-if="repo.data && !allowed" :error="refused" />
    <Loading v-else-if="found.loading" />
    <section v-else-if="choosing && found.data" class="box" aria-labelledby="ni-choose">
      <header class="box-header"><h1 id="ni-choose" class="h">New issue</h1></header>
      <ul class="list">
        <li v-for="t in found.data.issues" :key="t.file" class="box-row">
          <div class="what">
            <strong>{{ t.name }}</strong>
            <span v-if="t.error" class="small text-danger">This template can't be used: {{ t.error }}</span>
            <span v-else-if="t.about" class="small secondary">{{ t.about }}</span>
          </div>
          <RouterLink v-if="t.error" :to="blobLink(repoRef, repo.data!.default_branch, t.path)" class="btn btn-small">View file</RouterLink>
          <RouterLink v-else :to="{ query: { template: t.file } }" class="btn btn-small btn-primary" :aria-label="`Get started: ${t.name}`">Get started</RouterLink>
        </li>
        <li v-for="l in found.data.contact_links" :key="l.url" class="box-row">
          <div class="what">
            <strong>{{ l.name }}</strong>
            <span v-if="l.about" class="small secondary">{{ l.about }}</span>
          </div>
          <a :href="l.url" class="btn btn-small" rel="noopener noreferrer nofollow" target="_blank" :aria-label="`Open: ${l.name}`"><Icon name="link" />Open</a>
        </li>
        <li v-if="found.data.blank_issues_enabled || triage" class="box-row">
          <div class="what"><strong>Blank issue</strong><span class="small secondary">Start from nothing.</span></div>
          <RouterLink :to="{ query: { blank: '1' } }" class="btn btn-small" aria-label="Get started: Blank issue">Get started</RouterLink>
        </li>
      </ul>
      <p v-if="found.data.config_error" class="config small text-danger">The templates' config.yml is ignored: {{ found.data.config_error }}</p>
    </section>
    <form v-else class="form box" @submit.prevent="create">
      <h1 class="h">New issue<span v-if="chosen" class="secondary">: {{ chosen.name }}</span></h1>
      <div class="field">
        <label for="ni-title">Title</label>
        <input id="ni-title" v-model="title" class="input" required maxlength="256" autocomplete="off" />
      </div>
      <TemplateFields v-if="chosen?.fields" v-model="answers" :fields="chosen.fields" />
      <div v-else class="field">
        <label for="ni-body">Description</label>
        <MarkdownInput id="ni-body" v-model="body" rows="12" maxlength="65536" placeholder="Markdown is supported" />
      </div>
      <div v-if="usable.length" class="field">
        <label for="ni-type">Type</label>
        <select id="ni-type" v-model="typeName" class="input narrow">
          <option value="">None</option>
          <option v-for="ty in usable" :key="ty.id" :value="ty.name">{{ ty.name }}</option>
        </select>
      </div>
      <div v-if="ownFields.length" class="planning">
        <div v-for="f in ownFields" :key="f.id" class="field">
          <label :for="`ni-f-${f.id}`">{{ f.name }}</label>
          <select v-if="f.data_type === 'single_select'" :id="`ni-f-${f.id}`" v-model="values[f.id]" class="input">
            <option :value="undefined">None</option>
            <option v-for="o in f.options" :key="o.id" :value="o.id">{{ o.name }}</option>
          </select>
          <input
            v-else
            :id="`ni-f-${f.id}`"
            v-model="values[f.id]"
            class="input"
            :type="f.data_type === 'number' ? 'number' : f.data_type === 'date' ? 'date' : 'text'"
            :step="f.data_type === 'number' ? 'any' : undefined"
            maxlength="1024"
            autocomplete="off"
          />
        </div>
      </div>
      <label class="choice">
        <input v-model="confidential" type="checkbox" />
        <span><strong>Confidential</strong> <span class="help">Only you, its assignees and people who can read confidential issues here will see it. Use it for security problems and private data.</span></span>
      </label>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !title.trim()">{{ confidential ? "Open confidential issue" : "Open issue" }}</button>
        <RouterLink v-if="found.data?.issues.length" :to="{ query: {} }" class="btn">Other templates</RouterLink>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </div>
    </form>
  </div>
</template>

<style scoped>
.new-issue {
  max-width: 880px;
}

.form {
  padding: var(--space-4);
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.what {
  display: flex;
  flex: 1;
  flex-direction: column;
  min-width: 0;
  overflow-wrap: anywhere;
}

.config {
  margin: 0;
  padding: var(--space-3) var(--space-4);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
}

.narrow {
  width: 220px;
}

.planning {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(180px, 1fr));
  gap: var(--space-3);
}
</style>
