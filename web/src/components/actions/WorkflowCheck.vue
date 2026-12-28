<script setup lang="ts">
// A workflow being edited, checked by Hagane's own parser (lintWorkflow)
// a moment after each change: what a run of it would refuse or ignore, at
// a line and column, which a click moves the cursor to. It never stops
// the commit.
import { computed, onBeforeUnmount, ref, watch } from "vue";
import { api } from "@/api/client";
import type { WorkflowProblem } from "@/api/types";
import Icon from "@/components/Icon.vue";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { tally, where } from "@/lib/workflowLint";

const props = defineProps<{ repo: RepoRef; gitRef: string; path: string; text: string }>();
const emit = defineEmits<{ jump: [line: number, column: number] }>();

const problems = ref<WorkflowProblem[] | null>(null);
const checking = ref(false);
const error = ref("");
let timer: ReturnType<typeof setTimeout> | undefined;
let seq = 0;
async function check() {
  const mine = ++seq;
  checking.value = true;
  try {
    const r = await call(
      api.POST("/repos/{owner}/{repo}/actions/lint", {
        params: { path: props.repo },
        body: { path: props.path, content: props.text, ...(props.gitRef ? { ref: props.gitRef } : {}) },
      }),
    );
    if (mine !== seq) return;
    problems.value = r.problems;
    error.value = "";
  } catch (e) {
    if (mine !== seq) return;
    error.value = failure(e);
  } finally {
    if (mine === seq) checking.value = false;
  }
}
watch(
  () => [props.path, props.text, props.gitRef, props.repo.owner, props.repo.repo],
  () => {
    clearTimeout(timer);
    timer = setTimeout(() => void check(), 600);
  },
  { immediate: true },
);
onBeforeUnmount(() => {
  clearTimeout(timer);
  seq++;
});
const summary = computed(() => (problems.value ? tally(problems.value) : ""));
</script>

<template>
  <section class="box check" aria-labelledby="wc-h">
    <h3 id="wc-h" class="box-header hh">
      <span class="grow">Workflow check</span>
      <span class="small secondary normal" aria-live="polite">
        <template v-if="checking && !problems">Checking…</template>
        <template v-else-if="problems && !problems.length"><Icon name="check" class="text-success" :size="12" /> No problems found</template>
        <template v-else-if="summary">{{ summary }}</template>
      </span>
    </h3>
    <p v-if="error" class="pad small text-danger" role="alert">Couldn't check it: {{ error }}</p>
    <ul v-if="problems?.length" class="problems">
      <li v-for="(p, i) in problems" :key="i" class="problem">
        <Icon
          :name="p.severity === 'error' ? 'x-circle-fill' : 'alert'"
          :class="p.severity === 'error' ? 'text-danger' : 'text-attention'"
          :size="14"
          :aria-label="p.severity === 'error' ? 'Error' : 'Warning'"
          role="img"
        />
        <button v-if="p.line > 0" type="button" class="jump small mono at" @click="emit('jump', p.line, p.column)">{{ where(p) }}</button>
        <span v-else class="small mono at secondary">{{ where(p) }}</span>
        <span class="grow msg">{{ p.message }}</span>
        <span class="small secondary">{{ p.rule }}</span>
      </li>
    </ul>
    <p class="pad small secondary">
      Read with the parser Hagane runs workflows with. Problems don't stop the commit; a workflow with errors makes a failed run, or none.
    </p>
  </section>
</template>

<style scoped>
.hh {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
}

.grow {
  flex: 1;
  min-width: 0;
}

.normal {
  font-weight: normal;
}

.pad {
  margin: 0;
  padding: var(--space-2) var(--space-3);
}

.problems {
  margin: 0;
  padding: 0;
  list-style: none;
}

.problem {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  padding: var(--space-2) var(--space-3);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.at {
  flex: none;
  white-space: nowrap;
}

.msg {
  overflow-wrap: anywhere;
}

.jump {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  cursor: pointer;
}

.jump:hover,
.jump:focus-visible {
  text-decoration: underline;
}
</style>
