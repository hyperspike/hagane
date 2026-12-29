<script setup lang="ts">
// The evidence on an issue (a section under its description) or a pull
// request (its Evidence tab): each piece as its latest version has it,
// opened in the side panel by its anchor (#evidence-N, its html_url).
// Those who may comment add more.
import { computed, ref } from "vue";
import { useRouter } from "vue-router";
import type { IssueArtifact } from "@/api/types";
import Byline from "@/components/Byline.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { evidenceHash, planProgress, TYPE_ICONS, typeLabel } from "@/lib/evidence";
import type { At } from "@/lib/evidenceCalls";
import { plural, shortSha } from "@/lib/format";
import type { Loaded } from "@/lib/load";
import EvidenceForm from "./EvidenceForm.vue";

const props = defineProps<{ at: At; pull: boolean; list: Loaded<IssueArtifact[]>; canAdd: boolean; tab?: boolean }>();
const emit = defineEmits<{ changed: [] }>();
const router = useRouter();
const adding = ref(false);
const items = computed(() => props.list.data ?? []);
const outdated = computed(() => items.value.filter((a) => a.outdated).length);
const plan = (a: IssueArtifact) => (a.type === "plan" ? planProgress(a.body) : undefined);

async function created(a: IssueArtifact) {
  adding.value = false;
  emit("changed");
  await router.replace({ hash: evidenceHash(a.number) });
}
</script>

<template>
  <section v-if="tab || items.length || canAdd || list.error" class="box" aria-labelledby="s-evidence">
    <header class="box-header head">
      <h2 id="s-evidence" class="h2">Evidence</h2>
      <span v-if="items.length" class="small secondary">{{ plural(items.length, "piece") }}<template v-if="outdated">, {{ outdated }} outdated</template></span>
      <button v-if="canAdd" type="button" class="btn btn-small" :aria-expanded="adding" @click="adding = !adding"><Icon name="plus" />Add</button>
    </header>
    <EvidenceForm v-if="adding" :at="at" :pull="pull" @created="created" @cancel="adding = false" />
    <ErrorState v-if="list.error" :error="list.error" />
    <Loading v-else-if="!list.data" />
    <ul v-else-if="items.length" class="list">
      <li v-for="a in items" :id="`evidence-${a.number}`" :key="a.id">
        <Icon :name="TYPE_ICONS[a.type]" class="muted" :label="typeLabel(a.type)" />
        <div class="main">
          <div class="title-row">
            <RouterLink :to="{ hash: evidenceHash(a.number) }" class="name">{{ a.name }}</RouterLink>
            <span v-if="a.outdated" class="tag tag-outline" title="Its latest version is about a commit that is no longer the head">Outdated</span>
            <span v-if="a.hidden_from_agents" class="tag tag-outline">Hidden from agents</span>
            <template v-if="plan(a)?.total">
              <progress class="bar" :max="plan(a)!.total" :value="plan(a)!.done" :aria-label="`${plan(a)!.done} of ${plan(a)!.total} done`" />
              <span class="small secondary">{{ plan(a)!.done }} of {{ plan(a)!.total }}</span>
            </template>
          </div>
          <p v-if="a.description" class="small secondary desc">{{ a.description }}</p>
          <p class="small muted meta">
            {{ typeLabel(a.type) }} · version {{ a.version }}<template v-if="a.commit_oid"> · on <span class="mono">{{ shortSha(a.commit_oid) }}</span></template> ·
            <Byline :who="a.updated_by_actor ?? a.creator" />&nbsp;<RelTime :at="a.updated_at" />
          </p>
        </div>
      </li>
    </ul>
    <p v-else-if="!adding" class="small muted empty">
      No evidence yet.<template v-if="tab"> Plans, test results, reviews and links that jobs, agents and people publish about this pull request show here, each with its versions.</template>
    </p>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.head {
  display: flex;
  gap: var(--space-2);
  align-items: center;
}

.head .h2 {
  flex: 1;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.list li {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
  padding: var(--space-2) var(--space-3);
}

.list li + li {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.main {
  flex: 1;
  min-width: 0;
  overflow-wrap: anywhere;
}

.title-row {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.name {
  font-weight: var(--font-weight-semibold);
}

.desc,
.meta {
  margin: 2px 0 0;
}

.meta {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0 var(--space-1);
}

.bar {
  width: 5rem;
  height: 0.5rem;
  accent-color: var(--color-success-text);
}

.empty {
  margin: 0;
  padding: var(--space-2) var(--space-3);
}
</style>
