<script setup lang="ts">
// Star a repo, for its header: your star and how many have, linking to who.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { session } from "@/lib/session";

type Star = { starred: boolean; count: number };
const props = defineProps<{ repo: RepoRef }>();
const star = ref<Star>();
const busy = ref(false);
const error = ref("");
const key = () => `${props.repo.owner}/${props.repo.repo}`;
watch(
  key,
  async (k) => {
    star.value = undefined;
    try {
      const s = await call(api.GET("/repos/{owner}/{repo}/star", { params: { path: props.repo } }));
      if (k === key()) star.value = s;
    } catch {
      // No control, then.
    }
  },
  { immediate: true },
);
async function toggle() {
  const p = { params: { path: props.repo } };
  busy.value = true;
  error.value = "";
  try {
    star.value = await callSettled(star.value?.starred ? api.DELETE("/repos/{owner}/{repo}/star", p) : api.PUT("/repos/{owner}/{repo}/star", p));
  } catch (x) {
    error.value = failure(x);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <span v-if="star" class="star">
    <button
      v-if="session.user?.kind === 'user'"
      type="button"
      class="btn btn-small"
      :aria-pressed="star.starred"
      :disabled="busy"
      @click="toggle"
    >
      <Icon :name="star.starred ? 'star-fill' : 'star'" />{{ star.starred ? "Starred" : "Star" }}
    </button>
    <RouterLink
      :to="{ name: 'stargazers', params: { owner: repo.owner, repo: repo.repo } }"
      class="count link-plain small"
      :title="`${star.count} ${star.count === 1 ? 'star' : 'stars'}: who`"
    >
      <Icon v-if="session.user?.kind !== 'user'" name="star" :size="12" />{{ star.count }}
    </RouterLink>
    <span v-if="error" class="small text-danger" role="alert">{{ error }}</span>
  </span>
</template>

<style scoped>
.star {
  display: inline-flex;
  align-items: center;
  gap: var(--space-1);
}

.star-fill,
[aria-pressed="true"] :deep(svg) {
  color: var(--color-attention-fg, #9a6700);
}
</style>
