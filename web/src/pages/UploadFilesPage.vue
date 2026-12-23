<script setup lang="ts">
// Files from the person's computer into a directory of a branch, as one
// commit. One that's there already is replaced, and the list says so.
import { computed, reactive, ref } from "vue";
import { useRoute } from "vue-router";
import CommitForm from "@/components/CommitForm.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { base64, branchHead, exists } from "@/lib/commitFiles";
import { checkPath, type CommitChange } from "@/lib/edit";
import { bytes, plural } from "@/lib/format";
import { guardLeaving } from "@/lib/leave";
import { param, treeLink } from "@/lib/links";
import { useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";

// The API takes 25 MiB a file, 100 files and 64 MiB a request, which base64 makes a third larger.
const EACH = 25 << 20;
const ALL = 45 << 20;
const COUNT = 100;

const route = useRoute();
const { ref: repoRef } = useRepo();
const gitRef = computed(() => param(route.params.ref));
const dir = computed(() => param(route.params.path));
const head = useLoad(
  () => [repoRef.value, gitRef.value],
  async () => ({ sha: await branchHead(repoRef.value, gitRef.value) }),
);

interface Upload {
  file: File;
  path: string;
  /** Whether the branch has it; undefined until known. */
  there: boolean | undefined;
}
const files = reactive<Upload[]>([]);
const committed = ref(false);
const over = ref(false);
function add(list: FileList | null | undefined) {
  for (const file of list ?? []) {
    const path = (dir.value ? `${dir.value}/` : "") + file.name;
    const at = files.findIndex((f) => f.path === path);
    if (at >= 0) files.splice(at, 1);
    files.push({ file, path, there: undefined });
    const u = files[files.length - 1]!;
    const sha = head.data!.sha;
    void (sha ? exists(repoRef.value, sha, path) : Promise.resolve(false)).then(
      (yes) => (u.there = yes),
      () => (u.there = false),
    );
  }
}
function picked(e: Event) {
  const el = e.target as HTMLInputElement;
  add(el.files);
  el.value = "";
}
const total = computed(() => files.reduce((n, f) => n + f.file.size, 0));
const blocked = computed(() => {
  if (!files.length) return "Choose the files first.";
  if (files.length > COUNT) return `At most ${COUNT} files in one commit.`;
  const big = files.find((f) => f.file.size > EACH);
  if (big) return `${big.file.name} is over ${bytes(EACH)}; push it with git.`;
  if (total.value > ALL) return `Together they're over ${bytes(ALL)}; commit them in parts.`;
  const bad = files.find((f) => checkPath(f.path));
  if (bad) return `${bad.file.name}: ${checkPath(bad.path)}`;
  return files.some((f) => f.there === undefined) ? "Checking what's there…" : "";
});
const changes = async (): Promise<CommitChange[]> =>
  Promise.all(files.map(async (f) => ({ action: f.there ? ("update" as const) : ("create" as const), path: f.path, content: await base64(f.file), encoding: "base64" as const })));
guardLeaving(() => !committed.value && files.length > 0);
</script>

<template>
  <div class="container page stack">
    <h1 class="h1">
      Upload files <span class="secondary small">to <span class="mono">{{ dir || repoRef.repo }}</span> on <span class="mono">{{ gitRef }}</span></span>
    </h1>
    <ErrorState v-if="head.error" :error="head.error" />
    <Loading v-else-if="!head.data" />
    <template v-else>
      <section
        class="box drop"
        :class="{ over }"
        aria-label="Files"
        @dragover.prevent="over = true"
        @dragleave="over = false"
        @drop.prevent="
          over = false;
          add($event.dataTransfer?.files);
        "
      >
        <p>
          <label for="upload-files">Drop files here, or choose them</label>
          <input id="upload-files" type="file" multiple @change="picked" />
        </p>
        <ul v-if="files.length" class="list">
          <li v-for="(f, i) in files" :key="f.path">
            <Icon name="file" class="secondary" />
            <span class="mono ellipsis">{{ f.path }}</span>
            <span class="small secondary">{{ bytes(f.file.size) }}</span>
            <span v-if="f.there" class="small text-attention">replaces the file there</span>
            <span class="spacer" />
            <button type="button" class="btn btn-small" :aria-label="`Remove ${f.path}`" @click="files.splice(i, 1)"><Icon name="x" /></button>
          </li>
        </ul>
      </section>
      <CommitForm
        :branch="gitRef"
        :head="head.data.sha"
        :subject="files.length === 1 ? `Upload ${files[0]!.file.name}` : `Upload ${plural(files.length, 'file')}`"
        :blocked="blocked"
        :changes="changes"
        :after="() => treeLink(repoRef, gitRef, dir)"
        @committed="committed = true"
      >
        <template #cancel><RouterLink :to="treeLink(repoRef, gitRef, dir)" class="btn">Cancel</RouterLink></template>
      </CommitForm>
    </template>
  </div>
</template>

<style scoped>
.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.drop {
  padding: var(--space-4);
}

.drop > p {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-3);
  margin: 0;
}

.drop.over {
  border-color: var(--color-accent-bg);
}

.list {
  margin: var(--space-3) 0 0;
  padding: 0;
  list-style: none;
}

.list li {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 6px 0;
  border-top: var(--border-width) solid var(--color-border-subtle);
}
</style>
