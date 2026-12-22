<script setup lang="ts">
// A run's artifacts: what its jobs uploaded, every attempt's that hasn't
// expired. A download is a plain link, so a large zip streams to disk
// rather than through the page; the server sends it as an attachment with a
// sandboxing CSP, since it's what a job made.
import { computed, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import type { WorkflowJob } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { bytes } from "@/lib/format";
import type { RepoRef } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Artifact = components["schemas"]["WorkflowArtifact"];
const props = defineProps<{ repo: RepoRef; run: number; jobs: WorkflowJob[]; canDelete: boolean }>();

// Reload as jobs finish (each may upload), and after a delete.
const round = ref(0);
const key = computed(() => `${props.repo.owner}/${props.repo.repo}#${props.run}#${props.jobs.filter((j) => j.finished_at).length}#${round.value}`);
const list = useLoad(key, () =>
  call(api.GET("/repos/{owner}/{repo}/actions/runs/{run_number}/artifacts", { params: { path: { ...props.repo, run_number: props.run } } })),
);
const items = computed(() => list.data?.items ?? []);
const attempts = computed(() => new Set(items.value.map((a) => a.attempt)).size > 1);
const jobName = (a: Artifact) => props.jobs.find((j) => j.id === a.job_id)?.name;
const href = (a: Artifact) => `/api/ui/repos/${encodeURIComponent(props.repo.owner)}/${encodeURIComponent(props.repo.repo)}/actions/artifacts/${a.id}/download`;
const zip = (a: Artifact) => a.content_type === "application/zip";

const error = ref("");
async function remove(a: Artifact) {
  if (!confirm(`Delete the artifact ${a.name}? Jobs of this run still running won't see it either.`)) return;
  error.value = "";
  try {
    await done(api.DELETE("/repos/{owner}/{repo}/actions/artifacts/{artifact_id}", { params: { path: { ...props.repo, artifact_id: a.id } } }));
    round.value++;
  } catch (e) {
    error.value = failure(e);
  }
}
</script>

<template>
  <section v-if="list.error || items.length" class="box" aria-labelledby="ra-h">
    <h3 id="ra-h" class="box-header hh"><Icon name="package" /> Artifacts <span v-if="items.length" class="counter">{{ items.length }}</span></h3>
    <ErrorState v-if="list.error" :error="list.error" />
    <ul v-else class="list">
      <li v-for="a in items" :key="a.id" class="row artifact">
        <Icon :name="zip(a) ? 'file-zip' : 'file'" class="secondary" />
        <div class="grow">
          <p>
            <a :href="href(a)" class="strong mono" :aria-label="`Download ${a.name}`">{{ a.name }}</a>
            {{ " " }}<span class="small secondary">{{ bytes(a.size) }}<template v-if="!zip(a)"> · {{ a.content_type }}</template></span>
          </p>
          <p class="small secondary">
            <template v-if="jobName(a)">From {{ jobName(a) }}</template><template v-else>Uploaded</template><template v-if="attempts">, attempt {{ a.attempt }}</template
            >{{ " " }}<RelTime :at="a.created_at" />; expires <RelTime :at="a.expires_at" />.
            <template v-if="a.digest"><span class="mono digest" :title="`The uploader's hash, not checked by Hagane`">{{ a.digest }}</span></template>
          </p>
        </div>
        <a :href="href(a)" class="btn btn-small" tabindex="-1" aria-hidden="true"><Icon name="download" />Download</a>
        <button v-if="canDelete" type="button" class="btn btn-small btn-danger" :aria-label="`Delete ${a.name}`" @click="remove(a)"><Icon name="trash" /></button>
      </li>
    </ul>
    <p v-if="error" class="pad text-danger" role="alert">{{ error }}</p>
  </section>
</template>

<style scoped>
.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.row p {
  margin: 0;
}

.grow {
  flex: 1;
  min-width: 0;
}

.digest {
  display: block;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.pad {
  margin: 0;
  padding: var(--space-3) var(--space-4);
}
</style>
