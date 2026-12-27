<script setup lang="ts">
// The repo's wiki (getWiki, updateWiki): on or off. Off, its pages aren't
// shown, edited, cloned or pushed, and are kept.
import { ref } from "vue";
import { api } from "@/api/client";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useRepo } from "@/lib/repo";

const { ref: repoRef } = useRepo();
const wiki = useLoad(
  () => [repoRef.value],
  () => call(api.GET("/repos/{owner}/{repo}/wiki", { params: { path: repoRef.value } })),
);
const busy = ref(false);
const error = ref("");
async function set(e: Event) {
  const el = e.target as HTMLInputElement;
  busy.value = true;
  error.value = "";
  try {
    wiki.data = await call(api.PUT("/repos/{owner}/{repo}/wiki", { params: { path: repoRef.value }, body: { enabled: el.checked } }));
  } catch (x) {
    error.value = failure(x);
    el.checked = !el.checked;
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section class="box" aria-labelledby="wiki-settings-h">
    <header class="box-header"><h2 id="wiki-settings-h" class="h-section">Wiki</h2></header>
    <p v-if="wiki.error" class="box-body text-danger" role="alert">{{ failure(wiki.error) }}</p>
    <p v-else-if="!wiki.data" class="box-body muted">Loading…</p>
    <div v-else class="box-body form">
      <label class="choice">
        <input type="checkbox" :checked="wiki.data.enabled" :disabled="busy" aria-describedby="wiki-help" @change="set" />
        <span>
          <span class="strong">Wiki</span>
          <span id="wiki-help" class="help">
            Pages of Markdown, in a git repository beside this one: those who read the repository read them, and those who push to it write them, here or by
            cloning it with <code>.wiki.git</code> in place of <code>.git</code>. Off, the pages are kept but not shown.
          </span>
        </span>
      </label>
      <span v-if="error" class="text-danger" role="alert">{{ error }}</span>
    </div>
  </section>
</template>
