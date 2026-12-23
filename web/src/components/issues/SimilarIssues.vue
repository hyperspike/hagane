<script setup lang="ts">
// The issues and pull requests closest in meaning to an issue, for its
// sidebar. It's an aid, so it takes no room when there is nothing to show:
// none are close, this Hagane has no embedding model, or the read failed.
import { onScopeDispose, ref, watch } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import ConfidentialTag from "./ConfidentialTag.vue";
import { hitIcon, hitLink, hitRepo, type IssueHit } from "@/lib/hits";
import type { RepoRef } from "@/lib/links";
import { ApiError, call } from "@/lib/load";
import { similar } from "@/lib/similar";

const props = defineProps<{ repo: RepoRef; number: number }>();
const items = ref<IssueHit[]>([]);
let timer: ReturnType<typeof setTimeout> | undefined;
let seq = 0;

// A new issue is compared within a minute of being opened, which is when a
// duplicate matters most: ask again until then.
const AGAIN_MS = 15_000;
const TRIES = 6;

async function load(tries: number) {
  const mine = seq;
  try {
    const r = await call(
      api.GET("/repos/{owner}/{repo}/issues/{number}/similar", { params: { path: { ...props.repo, number: props.number }, query: { limit: 5 } } }),
    );
    if (mine !== seq) return;
    items.value = r.items;
    if (r.pending && tries > 1) timer = setTimeout(() => void load(tries - 1), AGAIN_MS);
  } catch (e) {
    // No model: that won't change while the page is open.
    if (e instanceof ApiError && e.status === 503) similar.available = false;
  }
}
function stop() {
  seq++;
  clearTimeout(timer);
}
watch(
  () => `${props.repo.owner}/${props.repo.repo}#${props.number}`,
  () => {
    stop();
    items.value = [];
    if (similar.available) void load(TRIES);
  },
  { immediate: true },
);
onScopeDispose(stop);

const elsewhere = (h: IssueHit) => h.repository.owner !== props.repo.owner || h.repository.name !== props.repo.repo;
</script>

<template>
  <section v-if="items.length" class="side-section" aria-labelledby="s-similar">
    <h2 id="s-similar" class="h2">Possible duplicates</h2>
    <ul class="list">
      <li v-for="h in items" :key="h.id">
        <Icon :name="hitIcon(h).name" :class="hitIcon(h).cls" :label="hitIcon(h).label" />
        <div class="main">
          <RouterLink :to="hitLink(h)" class="title">{{ h.title }}</RouterLink>
          <span class="muted small where"><template v-if="elsewhere(h)">{{ hitRepo(h).owner }}/{{ hitRepo(h).repo }}</template>#{{ h.number }}</span>
          <ConfidentialTag v-if="h.confidential" />
        </div>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.list {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  margin: 0;
  padding: 0;
  list-style: none;
}

.list li {
  display: flex;
  gap: var(--space-2);
}

.main {
  min-width: 0;
  overflow-wrap: anywhere;
}

.title {
  font-size: var(--font-size-sm);
}

.where {
  display: block;
}

.merged {
  color: var(--color-text-link);
}

.done {
  color: var(--color-text-secondary);
}
</style>
