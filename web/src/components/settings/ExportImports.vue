<script setup lang="ts">
// Org settings › Export › Bring in an export (E3): an org export, from
// another org here or uploaded as its tar files, brought into this org
// while it has no repositories. Owners only, as exports are.
import { computed, onUnmounted, ref, watch } from "vue";
import { api } from "@/api/client";
import type { OrgExport, OrgExportImport } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { bytes, plural } from "@/lib/format";
import { importPeople, importProgress, importState, partOrder } from "@/lib/exports";
import { call, useLoad } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

const props = defineProps<{ org: string }>();
const path = computed(() => ({ org: props.org }));
const raw = { bodySerializer: (b: unknown) => b as BodyInit, headers: { "Content-Type": "application/x-tar" } };

// Only into an org with no repositories.
const ended = ref(0);
const empty = useLoad(() => `${props.org}#${ended.value}`, async () => (await call(api.GET("/orgs/{org}/repos", { params: { path: path.value, query: { limit: 1 } } }))).items.length === 0);

const imports = useLoad(path, () => call(api.GET("/orgs/{org}/export-imports", { params: { path: path.value } })));
async function refresh() {
  try {
    imports.data = await call(api.GET("/orgs/{org}/export-imports", { params: { path: path.value } }));
  } catch {
    // The next look tries again.
  }
}
const going = computed(() => (imports.data?.items ?? []).some((x) => x.state !== "finished" && x.state !== "failed"));
let timer: ReturnType<typeof setInterval> | undefined;
watch(
  going,
  (g, was) => {
    clearInterval(timer);
    timer = g ? setInterval(() => refresh(), 5000) : undefined;
    // One that ended may have brought repositories in.
    if (was && !g) ended.value++;
  },
  { immediate: true },
);
onUnmounted(() => clearInterval(timer));

const from = ref<"here" | "upload">("here");
const error = ref("");
const busy = ref(false);
const status = ref("");

// From another org here: its finished exports, to pick one.
const source = ref("");
const found = ref<OrgExport[] | null>(null);
const chosen = ref("");
async function find() {
  error.value = "";
  found.value = null;
  chosen.value = "";
  try {
    const p = await call(api.GET("/orgs/{org}/exports", { params: { path: { org: source.value.trim() } } }));
    found.value = p.items.filter((x) => x.state === "finished");
    chosen.value = found.value[0]?.id ?? "";
  } catch (e) {
    error.value = failure(e);
  }
}

// Uploaded: the tar files, in their parts' order.
const files = ref<File[]>([]);
function picked(e: Event) {
  files.value = partOrder([...((e.target as HTMLInputElement).files ?? [])]);
}

async function start() {
  error.value = "";
  busy.value = true;
  try {
    if (from.value === "here") {
      await call(api.POST("/orgs/{org}/export-imports", { params: { path: path.value }, body: { from_export: chosen.value } }));
    } else {
      const x = await call(api.POST("/orgs/{org}/export-imports", { params: { path: path.value }, body: { parts: files.value.length } }));
      for (const [i, f] of files.value.entries()) {
        status.value = `Uploading part ${i + 1} of ${files.value.length}…`;
        await done(
          api.PUT("/orgs/{org}/export-imports/{import_id}/parts/{n}", {
            params: { path: { ...path.value, import_id: x.id, n: i + 1 } },
            body: f as unknown as string,
            ...raw,
          }),
        );
      }
      files.value = [];
    }
    status.value = "";
    await refresh();
  } catch (e) {
    status.value = "";
    error.value = failure(e);
    await refresh();
  } finally {
    busy.value = false;
  }
}
const ready = computed(() => (from.value === "here" ? !!chosen.value : files.value.length > 0));
const leftOut = (x: OrgExportImport) => x.left_out.filter((l) => l.count > 0);
</script>

<template>
  <section class="stack" aria-labelledby="ei-h">
    <div>
      <h3 id="ei-h" class="h-section">Bring in an export</h3>
      <p class="muted small intro">
        An export of another organization, from here or from another Hagane, brought into this one. It goes only into an organization with no repositories. People
        are matched to accounts by login only for an export of this enterprise made here; otherwise by how they sign in, and the rest are kept as names, as an
        import from another forge keeps them. Secrets, runners and some settings can't come over; the import lists them.
      </p>
    </div>
    <ErrorState v-if="empty.error" :error="empty.error" />
    <Loading v-else-if="empty.data == null" />
    <p v-else-if="!empty.data && !going" class="box box-empty">This organization has repositories, so an export can't be brought into it. Make a new organization for it.</p>
    <form v-else-if="empty.data" class="box start" aria-label="Bring in an export" @submit.prevent="start">
      <fieldset class="plain choices" :disabled="busy || going">
        <legend class="small strong">From</legend>
        <label class="check"><input v-model="from" type="radio" value="here" /> An export of another organization here</label>
        <label class="check"><input v-model="from" type="radio" value="upload" /> Its tar files, downloaded from a Hagane</label>
      </fieldset>
      <template v-if="from === 'here'">
        <div class="field-row">
          <label for="ei-src">Organization</label>
          <input id="ei-src" v-model="source" class="input mono narrow" autocomplete="off" spellcheck="false" :disabled="busy || going" />
          <button type="button" class="btn btn-small" :disabled="!source.trim() || busy || going" @click="find">Find its exports</button>
        </div>
        <p v-if="found && !found.length" class="small secondary">It has no finished export. Export it first, under its own settings.</p>
        <fieldset v-else-if="found" class="plain choices" :disabled="busy || going">
          <legend class="small strong">Export</legend>
          <label v-for="x in found" :key="x.id" class="check">
            <input v-model="chosen" type="radio" :value="x.id" />
            <span>Made <RelTime :at="x.finished_at ?? x.created_at" /> by {{ x.requested_by?.login ?? "someone since deleted" }} · {{ bytes(x.bytes) }}</span>
          </label>
        </fieldset>
      </template>
      <template v-else>
        <div class="field">
          <label for="ei-files">Parts</label>
          <input id="ei-files" type="file" accept=".tar,application/x-tar" multiple :disabled="busy || going" @change="picked" />
          <p class="help small secondary">Every part, in one go. They're put in order by the number at the end of their names.</p>
        </div>
        <ol v-if="files.length" class="small files">
          <li v-for="f in files" :key="f.name">{{ f.name }} · {{ bytes(f.size) }}</li>
        </ol>
      </template>
      <button type="submit" class="btn btn-primary" :disabled="!ready || busy || going"><Icon name="archive" />Bring it in</button>
      <p v-if="status" class="small secondary" role="status">{{ status }}</p>
      <p v-if="going && !busy" class="small secondary">An import is going. Another can start once it ends.</p>
      <p v-if="error" class="text-danger small" role="alert">{{ error }}</p>
    </form>

    <ErrorState v-if="imports.error" :error="imports.error" />
    <ul v-else-if="imports.data?.items.length" class="box list">
      <li v-for="x in imports.data.items" :key="x.id" class="box-row">
        <p>
          <span class="strong">{{ importState(x) }}</span>
          <template v-if="x.state === 'running'"> · {{ importProgress(x) }}</template>
        </p>
        <p class="small secondary">
          By {{ x.requested_by?.login ?? "someone since deleted" }} <RelTime :at="x.created_at" /> ·
          {{ x.from_export ? "from an export here" : plural(x.parts, "uploaded part", "uploaded parts") }}<template v-if="x.finished_at">
            · ended <RelTime :at="x.finished_at"
          /></template>
        </p>
        <p v-if="x.error" class="small text-danger">{{ x.error }}</p>
        <p v-if="x.units_done" class="small">People: {{ importPeople(x.people) }}.</p>
        <details v-if="leftOut(x).length" class="small left">
          <summary>{{ plural(leftOut(x).reduce((n, l) => n + l.count, 0), "thing", "things") }} not brought in</summary>
          <ul>
            <li v-for="l in leftOut(x)" :key="l.kind"><span class="strong">{{ l.count }} {{ l.kind.replaceAll("_", " ") }}</span>: {{ l.why }}</li>
          </ul>
        </details>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.intro,
.box-row p {
  margin: var(--space-1) 0 0;
}

.start {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  gap: var(--space-3);
  padding: var(--space-4);
}

.start p {
  margin: 0;
}

.plain {
  border: 0;
  margin: 0;
  padding: 0;
  min-width: 0;
}

.choices {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.check {
  display: flex;
  gap: var(--space-2);
  align-items: baseline;
}

.narrow {
  max-width: 240px;
}

.files {
  margin: 0;
  padding-left: var(--space-5);
}

.box-row {
  display: block;
}

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.left {
  margin-top: var(--space-2);
}

.left ul {
  margin: var(--space-1) 0 0;
  padding-left: var(--space-5);
}
</style>
