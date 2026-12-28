<script setup lang="ts">
// A private vulnerability report (?report=1), which only its reporter and
// those who manage the repo's advisories see; or a new draft advisory, by
// one of them.
import { computed, ref } from "vue";
import { useRoute, useRouter } from "vue-router";
import { api } from "@/api/client";
import AdvisoryFields from "@/components/security/AdvisoryFields.vue";
import { createBody, formOf } from "@/lib/advisories";
import { advisoriesLink, advisoryLink } from "@/lib/links";
import { callSettled, failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef } = useRepo();
const report = computed(() => route.query.report !== undefined);
const form = ref(formOf());
const busy = ref(false);
const error = ref("");

async function submit() {
  busy.value = true;
  error.value = "";
  try {
    const opts = { params: { path: repoRef.value }, body: createBody(form.value) };
    const a = report.value
      ? await callSettled(api.POST("/repos/{owner}/{repo}/security-advisories/reports", opts))
      : await callSettled(api.POST("/repos/{owner}/{repo}/security-advisories", opts));
    await router.push(advisoryLink(repoRef.value, a.ghsa_id));
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="container page narrow">
    <h1 class="h1">{{ report ? "Report a vulnerability" : "New draft advisory" }}</h1>
    <p class="secondary intro">
      <template v-if="report">
        Your report is private: only you and those who manage this repository's security advisories see it, and you can talk it through with them on its page. If they accept it, it
        becomes a draft advisory, published once there is a fix.
      </template>
      <template v-else>A draft is seen only by those who manage advisories and the collaborators you add, until you publish it.</template>
    </p>
    <form class="box pad stack" :aria-label="report ? 'Report a vulnerability' : 'New draft advisory'" @submit.prevent="submit">
      <AdvisoryFields v-model="form" id-prefix="new-adv" />
      <p v-if="error" class="text-danger err" role="alert">{{ error }}</p>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || !form.summary.trim()">{{ report ? "Submit report" : "Create draft" }}</button>
        <RouterLink :to="advisoriesLink(repoRef)" class="btn">Cancel</RouterLink>
      </div>
    </form>
  </div>
</template>

<style scoped>
.h1 {
  margin: 0 0 var(--space-2);
  font-size: var(--font-size-h2);
}

.intro {
  margin: 0 0 var(--space-4);
}

.pad {
  padding: var(--space-4);
}

.stack {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.err {
  margin: 0;
}
</style>
