<script setup lang="ts">
// A pull request's files against its merge base, with the line comments
// that still apply shown at their lines. On a line's +: comment now, or
// add it to your pending review (kept by the server, seen only by you
// until you submit it at the top: approve, request changes or comment). A
// comment on the head's side can suggest a change, which those who may
// push apply as a commit.
import { groupThreads } from "@/lib/reviews";
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { FileDiff, Pull, PullReview, PullReviewComment } from "@/api/types";
import MarkdownInput from "@/components/MarkdownInput.vue";
import DiffFile from "@/components/DiffFile.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import LoadMore from "@/components/LoadMore.vue";
import Loading from "@/components/Loading.vue";
import { plural } from "@/lib/format";
import type { RepoRef } from "@/lib/links";
import { ApiError, call } from "@/lib/load";
import ReviewThread from "./ReviewThread.vue";
import LineAnnotations from "@/components/checks/LineAnnotations.vue";
import { place, type LineAnnotation } from "@/lib/annotations";
import { percent } from "@/lib/checks";
import type { components } from "@/api/schema";

type Side = "left" | "right";
export interface Draft {
  path: string;
  line: number;
  side: Side;
  body: string;
}
const props = defineProps<{
  pull: Pull;
  repo: RepoRef;
  comments: PullReviewComment[];
  pending: PullReview | undefined;
  canComment: boolean;
  canReview: boolean;
  canApply: boolean;
  busy: boolean;
}>();
const emit = defineEmits<{
  comment: [d: Draft];
  later: [d: Draft];
  review: [event: "approve" | "request_changes" | "comment", body: string];
  discard: [];
  apply: [c: PullReviewComment];
  reply: [root: PullReviewComment, body: string];
  resolve: [root: PullReviewComment, on: boolean];
  edit: [c: PullReviewComment, body: string];
  remove: [c: PullReviewComment];
}>();

const files = reactive({ items: [] as FileDiff[], next: undefined as string | undefined, loading: false, error: undefined as ApiError | undefined });
const ids = computed(() => ({ base: props.pull.merge_base_sha, head: props.pull.head.sha || props.pull.merge_commit_sha || "" }));
async function load(cursor?: string) {
  if (!ids.value.base || !ids.value.head) return;
  files.loading = true;
  try {
    const p = await call(
      api.GET("/repos/{owner}/{repo}/compare/files", {
        params: { path: props.repo, query: { base_id: ids.value.base, head_id: ids.value.head, limit: 50, highlight: true, ...(cursor ? { cursor } : {}) } },
      }),
    );
    files.items.push(...p.files);
    files.next = p.next_cursor ?? undefined;
  } catch (e) {
    files.error = e instanceof ApiError ? e : undefined;
  } finally {
    files.loading = false;
  }
}
watch(
  () => `${ids.value.base}..${ids.value.head}`,
  () => {
    Object.assign(files, { items: [], next: undefined, error: undefined });
    void load();
  },
  { immediate: true },
);

// The head's check annotations, at their lines where the diff shows them.
const checkNotes = reactive({ items: [] as LineAnnotation[], truncated: false });
watch(
  () => ids.value.head,
  async (sha) => {
    Object.assign(checkNotes, { items: [], truncated: false });
    if (!sha) return;
    try {
      const r = await call(api.GET("/repos/{owner}/{repo}/commits/{sha}/check-annotations", { params: { path: { ...props.repo, sha } } }));
      if (ids.value.head === sha) Object.assign(checkNotes, { items: r.items, truncated: r.truncated });
    } catch {
      // Annotations are extra: the files show without them.
    }
  },
  { immediate: true },
);
const placed = computed(() => place(checkNotes.items, files.items, !files.next && !files.loading));

// The coverage its check runs reported at the head, and its changed lines'.
const coverage = ref<components["schemas"]["PullCoverage"]>();
watch(
  () => ids.value.head,
  async (sha) => {
    coverage.value = undefined;
    if (!sha) return;
    try {
      const c = await call(api.GET("/repos/{owner}/{repo}/pulls/{number}/coverage", { params: { path: { ...props.repo, number: props.pull.issue.number } } }));
      if (ids.value.head === sha && c.reported) coverage.value = c;
    } catch {
      // Coverage is extra, as annotations are.
    }
  },
  { immediate: true },
);
const uncovered = computed(() => new Map((coverage.value?.files ?? []).map((f) => [f.path, new Set(f.uncovered_lines)])));

// Threads that still apply, by file and "side:line"; the outdated apart,
// as their lines may be gone.
const all = computed(() => groupThreads(props.comments));
const outdated = computed(() => all.value.filter((th) => th[0]!.outdated));
const threads = computed(() => {
  const byFile = new Map<string, Map<string, PullReviewComment[][]>>();
  for (const th of all.value) {
    const r = th[0]!;
    if (r.outdated) continue;
    const at = `${r.side}:${r.line}`;
    if (!byFile.has(r.path)) byFile.set(r.path, new Map());
    const m = byFile.get(r.path)!;
    if (!m.has(at)) m.set(at, []);
    m.get(at)!.push(th);
  }
  return byFile;
});

const pendingCount = computed(() => props.comments.filter((c) => c.pending).length);
const form = reactive({ path: "", side: "right" as Side, line: 0, body: "", text: "" });
function open(path: string, side: Side, line: number, text: string) {
  Object.assign(form, { path, side, line, body: "", text });
}
function suggest() {
  form.body = (form.body ? form.body.replace(/\n*$/, "\n\n") : "") + "```suggestion\n" + form.text + "\n```\n";
}
const formKey = computed(() => (form.path ? `${form.side}:${form.line}` : ""));
function annotated(path: string): Set<string> {
  const s = new Set(threads.value.get(path)?.keys() ?? []);
  for (const line of placed.value.at.get(path)?.keys() ?? []) s.add(`right:${line}`);
  if (form.path === path) s.add(formKey.value);
  return s;
}
function now() {
  emit("comment", { path: form.path, line: form.line, side: form.side, body: form.body });
  form.path = "";
}
function later() {
  emit("later", { path: form.path, line: form.line, side: form.side, body: form.body });
  form.path = "";
}

const reviewing = reactive({ open: false, body: "", event: "comment" as "approve" | "request_changes" | "comment" });
function submit() {
  emit("review", reviewing.event, reviewing.body);
}
/** Called by the page once the review went in. */
function reviewed() {
  Object.assign(reviewing, { open: false, body: "", event: "comment" });
}
defineExpose({ reviewed });
const needsBody = computed(() => reviewing.event !== "approve" && !pendingCount.value && !reviewing.body.trim());
</script>

<template>
  <div class="stack">
    <div v-if="canComment" class="review-bar">
      <p class="secondary small">
        <template v-if="pendingCount">{{ plural(pendingCount, "pending comment") }} in your review.</template>
        <template v-else-if="pending">Your review is started.</template>
        <template v-else>Hover a line and press + to comment on it.</template>
      </p>
      <span class="spacer" />
      <button type="button" class="btn btn-primary btn-small" :aria-expanded="reviewing.open" @click="reviewing.open = !reviewing.open">
        Review changes<template v-if="pendingCount"> ({{ pendingCount }})</template>
      </button>
      <button v-if="pending" type="button" class="btn btn-small" :disabled="busy" @click="emit('discard')">Discard review</button>
    </div>
    <form v-if="reviewing.open" class="box review-form" @submit.prevent="submit">
      <label for="rv-body" class="label">Your review</label>
      <MarkdownInput id="rv-body" v-model="reviewing.body" rows="4" placeholder="Markdown is supported" />
      <fieldset class="field">
        <legend class="sr-only">Your verdict</legend>
        <label class="choice"><input v-model="reviewing.event" type="radio" value="comment" /><span><strong>Comment</strong> <span class="help">Feedback, without a verdict.</span></span></label>
        <label class="choice" :class="{ off: !canReview }">
          <input v-model="reviewing.event" type="radio" value="approve" :disabled="!canReview" />
          <span><strong>Approve</strong> <span class="help">{{ canReview ? "It can be merged." : "Not on your own pull request." }}</span></span>
        </label>
        <label class="choice" :class="{ off: !canReview }">
          <input v-model="reviewing.event" type="radio" value="request_changes" :disabled="!canReview" />
          <span><strong>Request changes</strong> <span class="help">{{ canReview ? "It must change before it can merge." : "Not on your own pull request." }}</span></span>
        </label>
      </fieldset>
      <div class="form-actions">
        <button type="submit" class="btn btn-primary" :disabled="busy || needsBody">Submit review</button>
        <span v-if="needsBody" class="small muted">Write something, or add line comments.</span>
      </div>
    </form>

    <details v-if="outdated.length" class="box outdated">
      <summary class="box-header">{{ plural(outdated.length, "outdated conversation") }}, on lines the branch has since changed</summary>
      <div class="outdated-body">
        <ReviewThread
          v-for="th in outdated"
          :key="th[0]!.id"
          :comments="th"
          :can-reply="canComment"
          :can-apply="false"
          :busy="busy"
          show-path
          @reply="(r, b) => emit('reply', r, b)"
          @resolve="(r, on) => emit('resolve', r, on)"
          @edit="(c, b) => emit('edit', c, b)"
          @remove="(c) => emit('remove', c)"
        />
      </div>
    </details>
    <p v-if="coverage" class="box box-body small coverage">
      <Icon name="checklist" />
      <span v-if="coverage.changed?.lines">
        <strong>{{ percent(coverage.changed.covered, coverage.changed.lines) }}</strong> of the changed lines that tests could run did
        ({{ coverage.changed.covered }} of {{ coverage.changed.lines }}).
      </span>
      <span v-else>The coverage reports have none of the changed lines.</span>
      <span class="secondary">
        {{ percent(coverage.head?.covered ?? 0, coverage.head?.lines ?? 0) }} of lines are covered at the head. A bar by a line number marks one no test ran.
      </span>
    </p>
    <details v-if="placed.elsewhere.length || checkNotes.truncated" class="box outdated">
      <summary class="box-header">
        <Icon name="alert" /> {{ plural(placed.elsewhere.length, "check annotation") }} on lines the diff doesn't show
        <template v-if="checkNotes.truncated"> (and more on the checks)</template>
      </summary>
      <div class="box-body"><LineAnnotations :repo="repo" :items="placed.elsewhere" show-path /></div>
    </details>
    <p v-if="!ids.head" class="box box-empty">The head branch is gone, so its files can't be shown.</p>
    <ErrorState v-else-if="files.error" :error="files.error" />
    <Loading v-else-if="files.loading && !files.items.length" />
    <p v-else-if="!files.items.length" class="box box-empty">No changed files.</p>
    <DiffFile
      v-for="f in files.items"
      :key="f.path"
      :repo="repo"
      :file="f"
      :head-id="ids.head"
      :commentable="canComment"
      :annotated="annotated(f.path)"
      :uncovered="uncovered.get(f.path)"
      @comment="(side, line, text) => open(f.path, side, line, text)"
    >
      <template #line="{ side, line }">
        <div class="annotations">
          <LineAnnotations v-if="side === 'right' && placed.at.get(f.path)?.get(line)" :repo="repo" :items="placed.at.get(f.path)!.get(line)!" />
          <ReviewThread
            v-for="th in threads.get(f.path)?.get(`${side}:${line}`) ?? []"
            :key="th[0]!.id"
            :comments="th"
            :can-reply="canComment"
            :can-apply="canApply"
            :busy="busy"
            @apply="(c) => emit('apply', c)"
            @reply="(r, b) => emit('reply', r, b)"
            @resolve="(r, on) => emit('resolve', r, on)"
            @edit="(c, b) => emit('edit', c, b)"
            @remove="(c) => emit('remove', c)"
          />
          <form v-if="form.path === f.path && formKey === `${side}:${line}`" class="line-form" @submit.prevent="now">
            <label :for="`lf-${f.path}`" class="sr-only">Comment on line {{ line }}</label>
            <MarkdownInput :id="`lf-${f.path}`" v-model="form.body" rows="3" placeholder="Leave a comment" />
            <div class="form-actions">
              <button v-if="side === 'right'" type="button" class="btn btn-small" title="Propose new text for this line" @click="suggest">Suggest a change</button>
              <span class="spacer" />
              <button type="button" class="btn btn-small btn-primary" :disabled="busy || !form.body.trim()" @click="later">{{ pending ? "Add to review" : "Start a review" }}</button>
              <button type="submit" class="btn btn-small" :disabled="busy || !form.body.trim()">Comment now</button>
              <button type="button" class="btn btn-small" @click="form.path = ''">Cancel</button>
            </div>
          </form>
        </div>
      </template>
    </DiffFile>
    <LoadMore v-if="files.next" :loading="files.loading" @more="load(files.next)" />
    <p v-if="!canComment && pull.issue.state === 'open'" class="small muted"><Icon name="lock" :size="12" /> You can read, but not comment.</p>
  </div>
</template>

<style scoped>
.coverage {
  display: flex;
  gap: var(--space-2);
  flex-wrap: wrap;
  align-items: baseline;
}

.outdated summary {
  cursor: pointer;
}

.outdated-body {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-3) var(--space-4);
}

.review-bar {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.review-bar p {
  margin: 0;
}

.spacer {
  flex: 1;
}

.review-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
}

.label {
  font-weight: var(--font-weight-semibold);
}

.off {
  opacity: 0.6;
}

.annotations {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.line-form {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  max-width: 860px;
}

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}
</style>
