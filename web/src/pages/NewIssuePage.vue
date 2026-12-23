<script setup lang="ts">
// Open an issue: a title and a Markdown body. Labels, assignees and a
// milestone are set on the issue's page by those who triage.
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import MarkdownInput from "@/components/MarkdownInput.vue";
import ErrorState from "@/components/ErrorState.vue";
import { issueLink } from "@/lib/links";
import { ApiError } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const title = ref("");
const body = ref("");
const busy = ref(false);
const error = ref("");
const allowed = computed(() => !!repo.data?.viewer_permissions?.includes("repo.issues.create") && !repo.data.archived);
const refused = new ApiError(403, { title: "You can't open issues here", detail: "" });

async function create() {
  busy.value = true;
  error.value = "";
  try {
    const i = await callSettled(
      api.POST("/repos/{owner}/{repo}/issues", { params: { path: repoRef.value }, body: { title: title.value.trim(), ...(body.value.trim() ? { body: body.value } : {}) } }),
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
    <form v-else class="form box" @submit.prevent="create">
      <h1 class="h">New issue</h1>
      <div class="field">
        <label for="ni-title">Title</label>
        <input id="ni-title" v-model="title" class="input" required maxlength="256" autocomplete="off" />
      </div>
      <div class="field">
        <label for="ni-body">Description</label>
        <MarkdownInput id="ni-body" v-model="body" rows="12" maxlength="65536" placeholder="Markdown is supported" />
      </div>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !title.trim()">Open issue</button>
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

.h {
  margin: 0;
  font-size: var(--font-size-h3);
}
</style>
