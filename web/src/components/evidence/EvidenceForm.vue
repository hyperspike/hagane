<script setup lang="ts">
// Adding evidence: its type (fixed once made), a name unique here, a
// description, and its first version: Markdown (images attached as in a
// comment), an HTML page, or a link. A pull request's version is about
// its head unless another commit is named.
import { computed, reactive, ref, useId } from "vue";
import type { IssueArtifact } from "@/api/types";
import MarkdownInput from "@/components/MarkdownInput.vue";
import { isMarkdownType, TYPES } from "@/lib/evidence";
import { createEvidence, type At, type NewEvidence } from "@/lib/evidenceCalls";
import { failure } from "@/lib/mutate";

const props = defineProps<{ at: At; pull: boolean }>();
const emit = defineEmits<{ created: [a: IssueArtifact]; cancel: [] }>();
const id = useId();
const e = reactive<NewEvidence>({ type: "generic", name: "", description: "", body: "", url: "", commit_oid: "" });
const busy = ref(false);
const error = ref("");
const help = computed(() => TYPES.find((x) => x.type === e.type)?.help ?? "");
const ready = computed(() => !!e.name.trim() && (e.type === "link" ? !!e.url.trim() : !!e.body.trim()));

async function submit() {
  busy.value = true;
  error.value = "";
  try {
    emit("created", await createEvidence(props.at, props.pull, e));
  } catch (err) {
    error.value = failure(err);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <form class="add stack" @submit.prevent="submit">
    <div class="field-row">
      <div class="field">
        <label :for="`${id}-type`">Type</label>
        <select :id="`${id}-type`" v-model="e.type" class="input">
          <option v-for="x in TYPES" :key="x.type" :value="x.type">{{ x.label }}</option>
        </select>
      </div>
      <div class="field grow">
        <label :for="`${id}-name`">Name</label>
        <input :id="`${id}-name`" v-model="e.name" class="input" maxlength="231" required placeholder="Test results" autocomplete="off" />
      </div>
    </div>
    <p class="help small">{{ help }} The type can't change later.</p>
    <div class="field">
      <label :for="`${id}-desc`">Description <span class="muted">(optional)</span></label>
      <input :id="`${id}-desc`" v-model="e.description" class="input" maxlength="1000" autocomplete="off" />
    </div>
    <div v-if="e.type === 'link'" class="field">
      <label :for="`${id}-url`">URL</label>
      <input :id="`${id}-url`" v-model="e.url" class="input" type="url" maxlength="2000" required placeholder="https://" autocomplete="off" spellcheck="false" />
    </div>
    <div v-else-if="isMarkdownType(e.type)" class="field">
      <label :for="`${id}-body`">Body</label>
      <MarkdownInput :id="`${id}-body`" v-model="e.body" rows="8" placeholder="Markdown is supported" />
    </div>
    <div v-else class="field">
      <label :for="`${id}-html`">HTML</label>
      <textarea :id="`${id}-html`" v-model="e.body" class="input mono" rows="8" spellcheck="false" placeholder="<!doctype html>…" />
      <span class="help">Shown in a sandbox: scripts don't run, nothing is loaded, and images must be data: URLs.</span>
    </div>
    <div class="field">
      <label :for="`${id}-commit`">Commit <span class="muted">(optional)</span></label>
      <input :id="`${id}-commit`" v-model="e.commit_oid" class="input mono" maxlength="64" :placeholder="pull ? 'The head' : 'A full SHA'" autocomplete="off" spellcheck="false" />
      <span class="help">{{ pull ? "What it is about. Left empty, the pull request's head: when the branch moves on, it shows as outdated." : "What it is about, if a commit." }}</span>
    </div>
    <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    <div class="form-actions">
      <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !ready">Add evidence</button>
      <button type="button" class="btn btn-small" @click="emit('cancel')">Cancel</button>
    </div>
  </form>
</template>

<style scoped>
.add {
  padding: var(--space-3);
  border-bottom: var(--border-width) solid var(--color-border-default);
}

.grow {
  flex: 1;
  min-width: 12rem;
}

.help {
  margin: 0;
  color: var(--color-text-muted);
}
</style>
