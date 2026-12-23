<script setup lang="ts">
// A new release, or changes to one. With files, a new one is kept as a
// draft until they're all there, and published after, so nobody (a workflow
// or a webhook included) sees it without them.
import { computed, reactive, ref, watch } from "vue";
import { useRoute, useRouter } from "vue-router";
import { allBranches, api } from "@/api/client";
import type { Release } from "@/api/types";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { bytes } from "@/lib/format";
import { guardLeaving } from "@/lib/leave";
import { param, releaseLink, releasesLink } from "@/lib/links";
import { ApiError, call, useLoad } from "@/lib/load";
import { callSettled, done, failure } from "@/lib/mutate";
import { checkTag, pick } from "@/lib/release";
import { useRepo } from "@/lib/repo";

const route = useRoute();
const router = useRouter();
const { ref: repoRef, repo } = useRepo();
const editing = computed(() => param(route.params.tag));
const allowed = computed(() => !repo.data?.archived && !!repo.data?.viewer_permissions?.includes("repo.releases.write"));
const refused = new ApiError(403, { title: "You can't release here", detail: "" });

/** The release as the server has it, once it does. */
const saved = ref<Release>();
const form = reactive({ tag: "", target: "", title: "", body: "", prerelease: false, can_be_latest: true });
const files = ref<File[]>([]);
const snapshot = () => JSON.stringify(form);
let clean = snapshot();
const left = ref(false);

function show(r: Release) {
  saved.value = r;
  Object.assign(form, { tag: r.tag, target: r.target, title: r.title, body: r.body, prerelease: r.prerelease, can_be_latest: r.can_be_latest });
  clean = snapshot();
}
const found = useLoad(
  () => [repoRef.value, editing.value],
  async () => {
    const path = repoRef.value;
    const [branches, tags, release] = await Promise.all([
      allBranches(path.owner, path.repo),
      call(api.GET("/repos/{owner}/{repo}/tags", { params: { path, query: { limit: 100 } } })),
      editing.value ? call(api.GET("/repos/{owner}/{repo}/tags/{tag}/release", { params: { path: { ...path, tag: editing.value } } })) : undefined,
    ]);
    return { branches, tags, release };
  },
);
watch(
  () => found.data,
  (d) => {
    if (d?.release) show(d.release);
  },
);
guardLeaving(() => !left.value && (snapshot() !== clean || files.value.length > 0), "saving");

const published = computed(() => !!saved.value && !saved.value.draft);
const tag = computed(() => form.tag.trim());
const tagged = computed(() => !!found.data?.tags.items.some((t) => t.name === tag.value));
const targets = computed(() => {
  const b = found.data?.branches ?? [];
  return form.target && !b.includes(form.target) ? [form.target, ...b] : b;
});
const wrong = computed(() => (tag.value ? checkTag(tag.value) : ""));

const busy = ref("");
const error = ref("");
async function act(what: string, f: () => Promise<void>) {
  busy.value = what;
  error.value = "";
  try {
    await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = "";
  }
}

const over = ref(false);
function add(list: FileList | null | undefined) {
  const p = pick(saved.value?.assets.map((a) => a.name) ?? [], files.value, list ?? []);
  files.value = p.files;
  error.value = p.refused;
}
function picked(e: Event) {
  const el = e.target as HTMLInputElement;
  add(el.files);
  el.value = "";
}
const removing = ref("");
const removeAsset = (id: string) =>
  act("Removing the file…", async () => {
    const r = saved.value!;
    await done(api.DELETE("/repos/{owner}/{repo}/releases/{release_id}/assets/{asset_id}", { params: { path: { ...repoRef.value, release_id: r.id, asset_id: id } } }));
    r.assets = r.assets.filter((a) => a.id !== id);
  });

const replacing = ref(false);
const notes = () =>
  act("Writing the notes…", async () => {
    replacing.value = false;
    const n = await call(
      api.GET("/repos/{owner}/{repo}/releases/notes", { params: { path: repoRef.value, query: { tag: tag.value, ...(form.target ? { target: form.target } : {}) } } }),
    );
    form.body = n.body;
    if (!form.title.trim()) form.title = n.title;
  });

const raw = { bodySerializer: (b: unknown) => b as BodyInit, headers: { "Content-Type": "application/octet-stream" } };
const save = (draft: boolean) =>
  act("Saving…", async () => {
    const path = repoRef.value;
    const { target, body, prerelease, can_be_latest } = form;
    const fields = { title: form.title.trim(), body, prerelease, can_be_latest };
    const change = (b: Partial<typeof fields> & { tag?: string; target?: string; draft?: boolean }) =>
      callSettled(api.PATCH("/repos/{owner}/{repo}/releases/{release_id}", { params: { path: { ...path, release_id: saved.value!.id } }, body: b }));
    const waits = files.value.length > 0;
    const publish = !draft && !published.value;
    if (!saved.value) {
      saved.value = await callSettled(api.POST("/repos/{owner}/{repo}/releases", { params: { path }, body: { ...fields, tag: tag.value, target, draft: draft || waits } }));
    } else {
      saved.value = await change({ ...fields, ...(published.value ? {} : { tag: tag.value, target }), ...(publish && !waits ? { draft: false } : {}) });
    }
    clean = snapshot();
    for (const [i, f] of [...files.value].entries()) {
      busy.value = `Uploading ${f.name}${waits ? ` (${i + 1} of ${files.value.length + i})` : ""}…`;
      const a = await callSettled(
        api.POST("/repos/{owner}/{repo}/releases/{release_id}/assets", {
          params: { path: { ...path, release_id: saved.value.id }, query: { name: f.name } },
          body: f as unknown as string,
          ...raw,
        }),
      );
      saved.value.assets.push(a);
      files.value = files.value.filter((x) => x !== f);
    }
    if (publish && waits) saved.value = await change({ draft: false });
    left.value = true;
    await router.push(releaseLink(path, saved.value.tag));
  });
</script>

<template>
  <div class="container page edit-release">
    <ErrorState v-if="repo.data && !allowed" :error="refused" />
    <ErrorState v-else-if="found.error" :error="found.error" />
    <Loading v-else-if="!found.data" />
    <form v-else class="form box" @submit.prevent="save(false)">
      <h1 class="h">{{ published ? "Edit release" : editing ? "Edit draft release" : "New release" }}</h1>
      <div class="field">
        <label for="rl-tag">Tag</label>
        <input id="rl-tag" v-model="form.tag" class="input mono short" required maxlength="255" autocomplete="off" list="rl-tags" placeholder="v1.0.0" :disabled="published" aria-describedby="rl-tag-help" />
        <datalist id="rl-tags"><option v-for="t in found.data.tags.items" :key="t.name" :value="t.name" /></datalist>
        <p id="rl-tag-help" class="help" :class="{ 'text-danger': wrong }">
          <template v-if="wrong">{{ wrong }}</template>
          <template v-else-if="published">A published release keeps its tag.</template>
          <template v-else-if="tagged">This tag exists, so the release is of the commit it's on.</template>
          <template v-else>An existing tag, or a new one to make when the release is published.</template>
        </p>
      </div>
      <div v-if="!published && !tagged" class="field">
        <label for="rl-target">Make the tag on</label>
        <select id="rl-target" v-model="form.target" class="input short">
          <option value="">{{ repo.data?.default_branch }} (default)</option>
          <option v-for="b in targets.filter((x) => x !== repo.data?.default_branch)" :key="b" :value="b">{{ b }}</option>
        </select>
      </div>
      <div class="field">
        <label for="rl-title">Title <span class="muted">(optional)</span></label>
        <input id="rl-title" v-model="form.title" class="input" maxlength="255" autocomplete="off" :placeholder="tag" />
      </div>
      <div class="field">
        <div class="label-row">
          <label for="rl-body">Notes</label>
          <button v-if="!replacing" type="button" class="btn btn-small" :disabled="!!busy || !tag || !!wrong" @click="form.body.trim() ? (replacing = true) : notes()">Generate notes</button>
          <template v-else>
            <button type="button" class="btn btn-small btn-danger" :disabled="!!busy" @click="notes">Replace the notes</button>
            <button type="button" class="btn btn-small" @click="replacing = false">Keep them</button>
          </template>
        </div>
        <textarea id="rl-body" v-model="form.body" class="input mono" rows="14" maxlength="100000" placeholder="Markdown is supported" />
      </div>
      <section
        class="field files"
        :class="{ over }"
        aria-label="Files"
        @dragover.prevent="over = true"
        @dragleave="over = false"
        @drop.prevent="
          over = false;
          add($event.dataTransfer?.files);
        "
      >
        <p class="pick">
          <label for="rl-files">Files: drop them here, or choose them</label>
          <input id="rl-files" type="file" multiple :disabled="!!busy" @change="picked" />
        </p>
        <ul v-if="files.length || saved?.assets.length">
          <li v-for="a in saved?.assets" :key="a.id">
            <Icon name="package" class="secondary" /><span class="name">{{ a.name }}</span><span class="small secondary">{{ bytes(a.size) }}</span>
            <span class="spacer" />
            <button v-if="removing !== a.id" type="button" class="btn btn-small" :aria-label="`Remove ${a.name}`" :disabled="!!busy" @click="removing = a.id"><Icon name="trash" /></button>
            <button v-else type="button" class="btn btn-small btn-danger" :disabled="!!busy" @click="removeAsset(a.id)">Remove it now</button>
          </li>
          <li v-for="f in files" :key="f.name">
            <Icon name="plus" class="secondary" /><span class="name">{{ f.name }}</span><span class="small secondary">{{ bytes(f.size) }}</span><span class="small muted">not uploaded yet</span>
            <span class="spacer" />
            <button type="button" class="btn btn-small" :aria-label="`Don't add ${f.name}`" :disabled="!!busy" @click="files = files.filter((x) => x !== f)"><Icon name="x" /></button>
          </li>
        </ul>
      </section>
      <label class="choice">
        <input v-model="form.prerelease" type="checkbox" />
        <span><strong>Prerelease</strong> <span class="help">Not ready for everyone; it's never the latest release.</span></span>
      </label>
      <label v-if="!form.prerelease" class="choice">
        <input v-model="form.can_be_latest" type="checkbox" />
        <span><strong>Can be the latest</strong> <span class="help">Untick for a fix to an older version.</span></span>
      </label>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="!!busy || !tag || !!wrong">{{ published ? "Save" : "Publish release" }}</button>
        <button v-if="!published" type="button" class="btn" :disabled="!!busy || !tag || !!wrong" @click="save(true)">Save draft</button>
        <RouterLink :to="editing ? releaseLink(repoRef, editing) : releasesLink(repoRef)" class="btn">Cancel</RouterLink>
        <p v-if="busy" class="secondary" role="status">{{ busy }}</p>
        <p v-if="error" class="text-danger" role="alert">{{ error }}<template v-if="saved?.draft && !editing"> It's kept as a draft.</template></p>
      </div>
    </form>
  </div>
</template>

<style scoped>
.edit-release {
  max-width: 880px;
}

.form {
  padding: var(--space-4);
}

.h {
  margin: 0;
  font-size: var(--font-size-h3);
}

.short {
  max-width: 320px;
}

.label-row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.label-row label {
  flex: 1;
  font-weight: var(--font-weight-semibold);
}

.files {
  padding: var(--space-3);
  border: var(--border-width) dashed var(--color-border-default);
  border-radius: var(--radius-md, 6px);
}

.files.over {
  border-color: var(--color-accent-bg);
}

.pick {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-3);
  margin: 0;
}

.files ul {
  margin: var(--space-2) 0 0;
  padding: 0;
  list-style: none;
}

.files li {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px 0;
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.name {
  overflow-wrap: anywhere;
}

p.help {
  margin: 0;
}
</style>
