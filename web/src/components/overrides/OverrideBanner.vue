<script setup lang="ts">
// On every page of a repo while an emergency override is active on it:
// who bypasses its rulesets, until when, why, and the thread it's for. Its
// holder, and those who may end overrides, can end it here.
import { computed, onUnmounted, ref } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import { issueLink, type RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { overridesChanged, timeLeft, type Override } from "@/lib/overrides";
import { session } from "@/lib/session";

const props = defineProps<{ repo: RepoRef }>();
const list = useLoad(
  () => `${props.repo.owner}/${props.repo.repo}#${overridesChanged.value}`,
  () => call(api.GET("/repos/{owner}/{repo}/overrides", { params: { path: props.repo } })).catch(() => null),
);
const items = computed(() => list.data?.items ?? []);
const me = computed(() => session.user);
const mayEnd = (o: Override) =>
  !!me.value?.enterprise && (o.holder === me.value.login || me.value.enterprise_permissions.includes("enterprise.overrides.write"));
// Re-read the time left twice a minute.
const now = ref(Date.now());
const tick = setInterval(() => (now.value = Date.now()), 30000);
onUnmounted(() => clearInterval(tick));
const error = ref("");
const busy = ref(false);
async function end(o: Override) {
  if (!me.value?.enterprise || !confirm(`End ${o.holder}'s emergency override on ${o.repo}? The rules apply to them again at once.`)) return;
  error.value = "";
  busy.value = true;
  try {
    await call(api.POST("/enterprises/{enterprise}/overrides/{override_id}/end", { params: { path: { enterprise: me.value.enterprise, override_id: o.id } } }));
    overridesChanged.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div v-if="items.length" class="container override-banner" role="status">
    <div v-for="o in items" :key="o.id" class="banner">
      <Icon name="shield" class="text-attention" />
      <div class="grow">
        <p>
          <strong>Emergency override:</strong> {{ o.holder === me?.login ? "you bypass" : `${o.holder} bypasses` }} this repository's rules,
          <span class="strong">{{ timeLeft(o.ends_at, now) }}</span>, for
          <RouterLink :to="issueLink(repo, o.issue_number)">#{{ o.issue_number }}</RouterLink>.
        </p>
        <p class="small secondary reason">{{ o.reason }}</p>
      </div>
      <button v-if="mayEnd(o)" type="button" class="btn btn-small" :disabled="busy" @click="end(o)">End it</button>
    </div>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
  </div>
</template>

<style scoped>
.override-banner {
  margin-top: var(--space-3);
}

.banner {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
  padding: var(--space-2) var(--space-3);
  border: 1px solid var(--color-attention-text);
  border-radius: var(--radius-default);
}

.banner p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.reason {
  white-space: pre-wrap;
  word-break: break-word;
}
</style>
