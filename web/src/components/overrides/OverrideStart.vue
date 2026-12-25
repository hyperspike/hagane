<script setup lang="ts">
// Starting an emergency override from a blocked pull request: for those
// with enterprise.overrides.write. The rules stop applying to you on this
// repository for the time chosen; the reason goes on this pull request's
// timeline, in the audit log and to the org's owners.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { LENGTHS, MIN_REASON, lengthWords, overridesChanged } from "@/lib/overrides";
import { session } from "@/lib/session";

const props = defineProps<{ repo: RepoRef; number: number }>();
const emit = defineEmits<{ started: [] }>();
const can = computed(() => session.user?.kind === "user" && !!session.user.enterprise_permissions.includes("enterprise.overrides.write"));
const open = ref(false);
const reason = ref("");
const minutes = ref(60);
const error = ref("");
const busy = ref(false);
const short = computed(() => reason.value.trim().length < MIN_REASON);
async function start() {
  if (!session.user?.enterprise) return;
  error.value = "";
  busy.value = true;
  try {
    await call(api.POST("/enterprises/{enterprise}/overrides", {
      params: { path: { enterprise: session.user.enterprise } },
      body: { repo: `${props.repo.owner}/${props.repo.repo}`, issue_number: props.number, reason: reason.value.trim(), minutes: minutes.value },
    }));
    open.value = false;
    reason.value = "";
    overridesChanged.value++;
    emit("started");
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div v-if="can" class="override-start">
    <button v-if="!open" type="button" class="btn btn-small" @click="open = true"><Icon name="shield" />Emergency override…</button>
    <form v-else class="stack-sm" aria-label="Start an emergency override" @submit.prevent="start">
      <p class="small">
        For the time you choose, no ruleset on this repository applies to you: not here, nor to your pushes. It's audited, it goes on
        this pull request's timeline, and the organization's owners are told. It gives you no permission you don't have.
      </p>
      <div class="field">
        <label for="ov-reason">Why the rules must give way</label>
        <textarea id="ov-reason" v-model="reason" class="input" rows="3" maxlength="2000" required />
        <p class="help small secondary">At least {{ MIN_REASON }} characters. Everyone who can read this pull request sees it.</p>
      </div>
      <div class="field-row">
        <label for="ov-len">For</label>
        <select id="ov-len" v-model.number="minutes" class="input input-small">
          <option v-for="m in LENGTHS" :key="m" :value="m">{{ lengthWords(m) }}</option>
        </select>
        <button type="submit" class="btn btn-small btn-danger" :disabled="busy || short">Start the override</button>
        <button type="button" class="btn btn-small" @click="open = false">Cancel</button>
      </div>
      <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    </form>
  </div>
</template>

<style scoped>
.override-start {
  padding: var(--space-2) 0 0;
}

.override-start p {
  margin: 0;
}
</style>
