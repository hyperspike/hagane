<script setup lang="ts">
// The runner scale sets scalers registered here (forge-operator's
// HaganeRunnerScaleSet, for one): their labels, their lease, and who
// manages them. Demand is split across the live ones. An admin removes
// one whose scaler is gone.
import { ref } from "vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import type { RunnerScope } from "@/lib/runnerScope";
import { leaseHelp, leaseState, leaseWords } from "@/lib/scaleSets";

const props = defineProps<{ scope: RunnerScope; scopeKey: string; noun: string }>();
const round = ref(0);
const sets = useLoad(() => `${props.scopeKey}#${round.value}`, () => props.scope.scaleSets());
const stateClass = { live: "text-success", held: "text-success", expired: "muted" } as const;
const removing = ref<number | null>(null);
const busy = ref(false);
const error = ref("");
async function remove(id: number) {
  busy.value = true;
  error.value = "";
  try {
    await props.scope.removeScaleSet(id);
    removing.value = null;
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="ss-h">
    <header class="box-header">
      <h2 id="ss-h" class="h">Scale sets</h2>
    </header>
    <p class="intro small secondary">
      Autoscalers register their scale sets here and renew a lease while they run. Each queued job of this {{ noun }} is counted for
      one live scale set only: a repository's before the organization's, then the one with the fewest labels, then the lowest name.
      Removing one whose scaler is gone gives its jobs to the others at once; a scaler still running registers it again.
    </p>
    <p v-if="error" class="text-danger pad err" role="alert">{{ error }}</p>
    <ErrorState v-if="sets.error" :error="sets.error" />
    <Loading v-else-if="sets.loading && !sets.data" />
    <p v-else-if="!sets.data?.items.length" class="box-empty">No scale sets are registered.</p>
    <ul v-else class="list">
      <li v-for="s in sets.data.items" :key="s.id" class="box-row row">
        <div class="grow">
          <p>
            <strong class="mono">{{ s.name }}</strong>
            {{ " " }}<span class="small" :class="stateClass[leaseState(s)]" :title="leaseHelp[leaseState(s)]">{{ leaseWords[leaseState(s)] }}</span>
            <span v-if="s.class === 'agent'" class="tag tag-outline">Agent</span>
          </p>
          <p class="small secondary">
            <span class="mono">{{ s.labels.join(", ") }}</span>
            · <template v-if="s.manager">managed by <strong>{{ s.manager }}</strong><template v-if="s.credential_name"> ({{ s.credential_name }})</template></template
            ><template v-else>its manager is gone</template>
            · renewed <RelTime :at="s.heartbeat_at" />
            · <template v-if="s.live">lease until <RelTime :at="s.lease_expires_at" /></template
            ><template v-else>lease ran out <RelTime :at="s.lease_expires_at" /></template>
          </p>
        </div>
        <button v-if="removing !== s.id" type="button" class="btn btn-small" :aria-label="`Remove ${s.name}`" @click="removing = s.id">Remove</button>
        <span v-else class="field-row">
          <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="remove(s.id)">Remove {{ s.name }}</button>
          <button type="button" class="btn btn-small" @click="removing = null">Cancel</button>
        </span>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.intro {
  margin: 0;
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.pad {
  padding: var(--space-4);
}

.err {
  margin: 0;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  gap: var(--space-3);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
