<script setup lang="ts">
// A version's signed attestations (docs/design/attestations.md §6): what
// each says, the run that made it, whether it verifies with a key Hagane
// publishes now, and how to check it yourself with cosign.
import { computed } from "vue";
import { api } from "@/api/client";
import CopyLine from "./CopyLine.vue";
import Icon from "./Icon.vue";
import RelTime from "./RelTime.vue";
import { cosignCommand, keyURL, predicateLabel } from "@/lib/attestations";
import { runLink, type RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const props = defineProps<{ repo: RepoRef; digest: string; name: string }>();
const list = useLoad(
  () => [props.repo, props.digest],
  () => call(api.GET("/repos/{owner}/{repo}/attestations", { params: { path: props.repo, query: { subject_digest: props.digest } } })),
);
const keys = useLoad(
  () => true,
  () => call(api.GET("/attestations/keys")),
);
const items = computed(() => list.data?.items ?? []);
function keyOf(id: string): string {
  const k = keys.data?.items.find((x) => x.key_id === id);
  return k && keys.data ? keyURL(keys.data.url, id, k.signs) : "";
}
</script>

<template>
  <section v-if="items.length" class="box" aria-labelledby="attestations-h">
    <h2 id="attestations-h" class="box-header h">Attestations</h2>
    <p class="pad small muted">Signed by this Hagane with its own key, from its records of who pushed the version and which run built it.</p>
    <ul class="list">
      <li v-for="a in items" :key="a.id" class="item">
        <div class="what">
          <span v-if="a.state === 'pending'" class="tag tag-outline">Not signed yet</span>
          <span v-else-if="a.verified" class="tag tag-outline text-success"><Icon name="check" /> Verified</span>
          <span v-else class="tag tag-outline text-danger">Not verified</span>
          <strong>{{ predicateLabel(a.predicate_type) }}</strong>
          <span class="small secondary">
            {{ a.source === "push" ? "written for the push" : "asked for by a job" }}
            <template v-if="a.run">
              in <RouterLink :to="runLink(repo, a.run.number)">run #{{ a.run.number }}</RouterLink> of <span class="mono">{{ a.run.workflow }}</span></template
            ><template v-if="a.created_by">, by {{ a.created_by.login }}</template>,
            <RelTime :at="a.signed_at ?? a.created_at" />
          </span>
        </div>
        <p v-if="a.state === 'pending' && a.error" class="small text-danger">Tried {{ a.tries }} times: {{ a.error }}</p>
        <p v-if="a.key_id" class="small muted mono key">Key {{ a.key_id.slice(0, 16) }}</p>
        <CopyLine v-if="a.state === 'signed' && name && keyOf(a.key_id)" label="Check it" :text="cosignCommand(name, digest, a.predicate_type, keyOf(a.key_id))" />
      </li>
    </ul>
  </section>
</template>

<style scoped>
.h,
.pad,
.item p {
  margin: 0;
}

.h {
  font-size: var(--font-size-body);
}

.pad {
  padding: var(--space-3) var(--space-4) 0;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

.item {
  display: grid;
  gap: var(--space-2);
  padding: var(--space-3) var(--space-4);
}

.item + .item {
  border-top: var(--border-width) solid var(--color-border-default);
}

.what {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.key {
  overflow-wrap: anywhere;
}
</style>
