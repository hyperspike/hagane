<script setup lang="ts">
// What a description or a comment said before its edits, newest first,
// with who wrote and who replaced each version. Someone who may delete
// issues can delete a version's text, for a leaked secret.
import { onMounted, ref } from "vue";
import type { components } from "@/api/schema";
import Byline from "@/components/Byline.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { ApiError } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Edit = components["schemas"]["IssueEdit"];
const props = defineProps<{ load: () => Promise<Edit[]>; remove?: ((id: string) => Promise<void>) | undefined }>();
const edits = ref<Edit[]>();
const error = ref<ApiError>();
const failed = ref("");
const busy = ref("");
async function refresh() {
  try {
    edits.value = await props.load();
  } catch (e) {
    error.value = e instanceof ApiError ? e : new ApiError(0, undefined);
  }
}
onMounted(refresh);
async function drop(e: Edit) {
  if (!props.remove) return;
  busy.value = e.id;
  failed.value = "";
  try {
    await props.remove(e.id);
    await refresh();
  } catch (err) {
    failed.value = failure(err);
  } finally {
    busy.value = "";
  }
}
</script>

<template>
  <section class="history" aria-label="Edit history">
    <ErrorState v-if="error" :error="error" />
    <Loading v-else-if="!edits" />
    <p v-else-if="!edits.length" class="muted small">No earlier versions.</p>
    <ol v-else class="list">
      <li v-for="e in edits" :key="e.id" class="version">
        <p class="small muted">
          Written by <Byline :who="e.author" />, replaced <RelTime :at="e.replaced_at" /> by <Byline :who="e.replaced_by" />
          <button v-if="remove && !e.deleted" type="button" class="btn btn-small btn-danger" :disabled="!!busy" @click="drop(e)">Delete this version</button>
        </p>
        <p v-if="e.deleted" class="muted small"><em>This version's text was deleted.</em></p>
        <pre v-else class="text">{{ e.body }}</pre>
      </li>
    </ol>
    <p v-if="failed" role="alert" class="text-danger small">{{ failed }}</p>
  </section>
</template>

<style scoped>
.history {
  padding: var(--space-3) var(--space-4);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.list {
  display: grid;
  gap: var(--space-3);
  margin: 0;
  padding: 0;
  list-style: none;
}

.version p {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-1);
  margin: 0;
}

.text {
  margin: var(--space-1) 0 0;
  padding: var(--space-2);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  background: var(--color-surface-inset);
  border-radius: var(--radius-default);
}
</style>
