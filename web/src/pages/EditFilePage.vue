<script setup lang="ts">
// A new file in a directory (/new), or a file of the branch to change or
// rename (/edit). The branch's head is read first and the file at it, so
// the commit can say what it was made against.
import { computed, nextTick, ref, watch } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import WorkflowCheck from "@/components/actions/WorkflowCheck.vue";
import CommitForm from "@/components/CommitForm.vue";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { branchHead } from "@/lib/commitFiles";
import { changeOf, checkPath, indentOf, keepEndings, type CommitChange } from "@/lib/edit";
import { guardLeaving } from "@/lib/leave";
import { blobLink, param, treeLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { useRepo } from "@/lib/repo";
import { isWorkflowPath, offsetOf } from "@/lib/workflowLint";

const route = useRoute();
const { ref: repoRef } = useRepo();
const gitRef = computed(() => param(route.params.ref));
const was = computed(() => param(route.params.path));
const making = computed(() => route.name === "new-file");

const data = useLoad(
  () => [repoRef.value, gitRef.value, was.value, making.value],
  async () => {
    const head = await branchHead(repoRef.value, gitRef.value);
    if (making.value) return { head, blob: undefined };
    return { head, blob: await call(api.GET("/repos/{owner}/{repo}/blob", { params: { path: repoRef.value, query: { ref: head || gitRef.value, path: was.value } } })) };
  },
);

const path = ref("");
const text = ref("");
// What the textarea holds for the file as it is: LF only.
const start = ref("");
const committed = ref(false);
const original = computed(() => data.data?.blob?.file.content ?? "");
const whyNot = computed(() => {
  const b = data.data?.blob;
  if (!b) return "";
  if (b.mode === "120000") return "a symbolic link";
  if (b.file.lfs_pointer) return "stored with Git LFS";
  if (b.file.binary || b.file.encoding !== "utf-8") return "not UTF-8 text";
  if (b.file.truncated) return "over 1 MiB";
  return "";
});
watch(
  () => data.data,
  (d) => {
    if (!d) return;
    path.value = making.value ? (was.value ? `${was.value}/` : "") : was.value;
    start.value = text.value = original.value.replace(/\r\n?/g, "\n");
    committed.value = false;
  },
  { immediate: true },
);

const cleanPath = computed(() => path.value.trim());
const change = computed<CommitChange | undefined>(() => {
  if (making.value) return { action: "create", path: cleanPath.value, content: text.value, encoding: "utf-8" };
  const same = whyNot.value || text.value === start.value;
  return changeOf(was.value, cleanPath.value, original.value, same ? undefined : keepEndings(original.value, text.value));
});
const blocked = computed(() => checkPath(cleanPath.value) || (change.value ? "" : "Nothing has changed yet."));
const base = (p: string) => p.slice(p.lastIndexOf("/") + 1);
const subject = computed(() => {
  if (making.value) return `Create ${base(cleanPath.value) || "a file"}`;
  const dir = was.value.slice(0, was.value.lastIndexOf("/") + 1);
  const to = cleanPath.value.startsWith(dir) ? cleanPath.value.slice(dir.length) : cleanPath.value;
  return cleanPath.value !== was.value ? `Rename ${base(was.value)} to ${to}` : `Update ${base(was.value)}`;
});
guardLeaving(() => !committed.value && !!data.data && (text.value !== start.value || (!making.value && cleanPath.value !== was.value)));

// Tab indents; Escape first lets it move on, for anyone on a keyboard.
const free = ref(false);
function key(e: KeyboardEvent) {
  if (e.key === "Escape") {
    free.value = true;
    return;
  }
  if (e.key !== "Tab" || e.shiftKey || e.ctrlKey || e.altKey || e.metaKey || free.value) return;
  e.preventDefault();
  const el = e.target as HTMLTextAreaElement;
  // insertText keeps the browser's undo; setRangeText is where it's gone.
  const unit = indentOf(start.value);
  if (!document.execCommand("insertText", false, unit)) {
    el.setRangeText(unit, el.selectionStart, el.selectionEnd, "end");
    text.value = el.value;
  }
}
const rows = computed(() => Math.min(40, Math.max(16, text.value.split("\n").length + 1)));
const pathInput = ref<HTMLInputElement>();
watch(
  () => data.data && making.value,
  (ok) => ok && void nextTick(() => pathInput.value?.focus()),
  { immediate: true },
);
// A workflow is checked as it's typed, against the branch's own calls.
const workflow = computed(() => !whyNot.value && isWorkflowPath(cleanPath.value));
const textArea = ref<HTMLTextAreaElement>();
function jump(line: number, column: number) {
  const el = textArea.value;
  if (!el) return;
  const at = offsetOf(text.value, line, column);
  el.focus();
  el.setSelectionRange(at, at);
  // Bring the line into view: the textarea scrolls, not the page.
  const lh = parseFloat(getComputedStyle(el).lineHeight) || 20;
  el.scrollTop = Math.max(0, (line - 3) * lh);
}
const back = computed(() => (making.value ? treeLink(repoRef.value, gitRef.value, was.value) : blobLink(repoRef.value, gitRef.value, was.value)));
</script>

<template>
  <div class="container page stack">
    <h1 class="h1">{{ making ? "New file" : "Edit file" }} <span class="secondary small">on <span class="mono">{{ gitRef }}</span></span></h1>
    <ErrorState v-if="data.error" :error="data.error" />
    <Loading v-else-if="!data.data" />
    <template v-else>
      <section class="box" aria-label="File">
        <div class="box-header field path">
          <label for="edit-path">Path</label>
          <input id="edit-path" ref="pathInput" v-model="path" class="input mono" maxlength="4096" spellcheck="false" autocomplete="off" placeholder="docs/guide.md" />
        </div>
        <p v-if="whyNot" class="box-empty">This file is {{ whyNot }}, so only its path can be changed here.</p>
        <template v-else>
          <label for="edit-text" class="sr-only">Contents</label>
          <textarea
            id="edit-text"
            ref="textArea"
            v-model="text"
            class="input mono text"
            :rows="rows"
            spellcheck="false"
            autocomplete="off"
            autocapitalize="off"
            wrap="off"
            aria-describedby="edit-tab"
            @keydown="key"
            @focus="free = false"
          />
          <p id="edit-tab" class="pad small secondary">Tab indents. Press Escape, then Tab, to move on.</p>
        </template>
      </section>
      <WorkflowCheck v-if="workflow" :repo="repoRef" :git-ref="data.data.head" :path="cleanPath" :text="text" @jump="jump" />
      <CommitForm
        :key="`${gitRef}:${was}`"
        :branch="gitRef"
        :head="data.data.head"
        :subject="subject"
        :blocked="blocked"
        :changes="async () => [change!]"
        :after="() => blobLink(repoRef, gitRef, cleanPath)"
        @committed="committed = true"
      >
        <template #cancel><RouterLink :to="back" class="btn">Cancel</RouterLink></template>
        <template #stale><a :href="$router.resolve(back).href" target="_blank" rel="noopener">See the file as it is now</a></template>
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

.path {
  display: flex;
  flex-direction: row;
  align-items: center;
  gap: var(--space-2);
}

.path .input {
  flex: 1;
  min-width: 0;
}

.text {
  display: block;
  width: 100%;
  border: 0;
  border-radius: 0;
  resize: vertical;
  tab-size: 4;
  font-size: var(--font-size-sm);
  line-height: 20px;
}

.pad {
  margin: 0;
  padding: var(--space-2) var(--space-3);
  border-top: var(--border-width) solid var(--color-border-subtle);
}
</style>
