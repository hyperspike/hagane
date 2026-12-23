<script setup lang="ts">
// Org settings › Code graph: the packages the org keeps private
// (getOrgGraphSettings, updateOrgGraphSettings), which Hagane never fetches
// from a public registry for any of its repos, in any ecosystem. Edited one
// pattern a line; stored as GOPRIVATE's comma-separated list.
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";
import { joinPatterns, splitPatterns } from "@/lib/privatemodules";

const MAX = 4096;
const { login, can } = useOrg();
const settings = useLoad(login, () => call(api.GET("/orgs/{org}/graph/settings", { params: { path: { org: login.value } } })));
const text = ref("");
let shown = "";
watch(
  () => settings.data,
  (s) => {
    if (!s || text.value !== shown) return; // never overwrite what's typed and not saved
    text.value = shown = splitPatterns(s.private_modules).join("\n");
  },
  { immediate: true },
);
const value = computed(() => joinPatterns(text.value));
const tooLong = computed(() => value.value.length > MAX);
const state = ref({ busy: false, error: "", saved: false });
async function save() {
  state.value = { busy: true, error: "", saved: false };
  try {
    settings.data = await call(api.PUT("/orgs/{org}/graph/settings", { params: { path: { org: login.value } }, body: { private_modules: value.value } }));
    text.value = shown = splitPatterns(settings.data.private_modules).join("\n");
    state.value.saved = true;
  } catch (e) {
    state.value.error = failure(e);
  } finally {
    state.value.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <section v-else class="box" aria-labelledby="ocg-h">
      <h2 id="ocg-h" class="box-header h">Private packages</h2>
      <form class="box-body stack" @submit.prevent="save">
        <p class="small secondary">
          A repository that fetches dependencies sends the names of the public packages its code uses to their registries. Hagane never fetches the packages
          listed here, for any repository of {{ login }}, in any ecosystem, so their names stay inside Hagane. Go modules under Hagane's own host are never fetched
          either: they're its repositories.
        </p>
        <div class="field">
          <label for="ocg-patterns">Patterns, one a line</label>
          <textarea
            id="ocg-patterns"
            v-model="text"
            class="input mono"
            rows="6"
            spellcheck="false"
            autocomplete="off"
            :readonly="!can('org.graph.settings.write')"
            aria-describedby="ocg-help"
          />
          <span id="ocg-help" class="help">
            A path prefix, as Go's GOPRIVATE takes it, where <code>*</code> matches within one segment: <code>example.com/acme/*</code> for Go modules,
            <code>@acme/*</code> for an npm scope, <code>acme-*</code> for Python distributions.
          </span>
        </div>
        <p v-if="tooLong" class="text-danger small" role="alert">The list is {{ value.length }} characters; it can be at most {{ MAX }}.</p>
        <div v-if="can('org.graph.settings.write')" class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="state.busy || tooLong">{{ state.busy ? "Saving…" : "Save" }}</button>
          <span v-if="state.saved" class="text-success" role="status">Saved.</span>
          <span v-if="state.error" class="text-danger" role="alert">{{ state.error }}</span>
        </div>
      </form>
    </section>
  </div>
</template>
