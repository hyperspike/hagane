<script setup lang="ts">
// What a run's steps wrote to $GITHUB_STEP_SUMMARY, by job; nothing when
// they wrote nothing. Read again as the run's jobs move on (state).
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import type { StepSummary } from "@/api/types";
import SafeHtml from "@/components/SafeHtml.vue";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ repo: RepoRef; run: number; state: string }>();
const items = ref<StepSummary[]>([]);
const error = ref("");
let gen = 0;
watch(
  () => [props.repo.owner, props.repo.repo, props.run, props.state].join(" "),
  async () => {
    const g = ++gen;
    try {
      const page = await call(
        api.GET("/repos/{owner}/{repo}/actions/runs/{run_number}/summaries", { params: { path: { ...props.repo, run_number: props.run } } }),
      );
      if (g !== gen) return;
      items.value = page.items;
      error.value = "";
    } catch (e) {
      if (g === gen) error.value = failure(e);
    }
  },
  { immediate: true },
);
const jobs = computed(() => {
  const by = new Map<number, { id: number; name: string; parts: StepSummary[] }>();
  for (const s of items.value) {
    const j = by.get(s.job_id) ?? { id: s.job_id, name: s.job_name, parts: [] };
    j.parts.push(s);
    by.set(s.job_id, j);
  }
  return [...by.values()];
});
</script>

<template>
  <p v-if="error" class="text-danger" role="alert">The run's summaries couldn't be read: {{ error }}</p>
  <section v-for="j in jobs" :key="j.id" class="box" :aria-label="`Summary of ${j.name}`">
    <h3 class="box-header hh">{{ j.name }} <span class="small secondary normal">summary</span></h3>
    <div class="pad"><SafeHtml v-for="p in j.parts" :key="p.step" :html="p.body_html" /></div>
  </section>
</template>

<style scoped>
.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.normal {
  font-weight: normal;
}

.pad {
  padding: var(--space-3) var(--space-4);
}
</style>
