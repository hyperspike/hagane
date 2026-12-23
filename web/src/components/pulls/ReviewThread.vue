<script setup lang="ts">
// A thread of line comments: the first and its replies, with reply,
// resolve, edit and delete where viewer_can allows. A resolved thread is
// folded. showPath heads it with the file and line (in the conversation).
import { computed, ref, watch } from "vue";
import type { PullReviewComment } from "@/api/types";
import MarkdownInput from "@/components/MarkdownInput.vue";
import Avatar from "@/components/Avatar.vue";
import Byline from "@/components/Byline.vue";
import Icon from "@/components/Icon.vue";
import { nameOf } from "@/lib/byline";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";

const props = defineProps<{ comments: PullReviewComment[]; canReply: boolean; busy: boolean; showPath?: boolean; canApply?: boolean }>();
const emit = defineEmits<{
  reply: [root: PullReviewComment, body: string];
  resolve: [root: PullReviewComment, on: boolean];
  edit: [c: PullReviewComment, body: string];
  remove: [c: PullReviewComment];
  apply: [c: PullReviewComment];
}>();
const root = computed(() => props.comments[0]!);
// The last lines of the diff it came with, from an import: the commit it
// was made on may be gone.
const code = computed(() => (root.value.diff_hunk ? root.value.diff_hunk.split("\n").filter((l) => !l.startsWith("@@")).slice(-6) : []));
const open = ref(!root.value.resolved);
// Resolving folds it; unresolving opens it again.
watch(() => root.value.resolved, (r) => (open.value = !r));
const draft = ref("");
const editing = ref("");
const edited = ref("");
const confirming = ref("");
function reply() {
  emit("reply", root.value, draft.value);
  draft.value = "";
}
</script>

<template>
  <div class="thread" :class="{ resolved: root.resolved }">
    <header class="thread-head small">
      <span v-if="showPath" class="mono">{{ root.path }}:{{ root.line }}<template v-if="root.side === 'left'"> (removed)</template></span>
      <span v-if="root.pending" class="tag tag-outline">Pending: only you see it</span>
      <span v-if="root.outdated" class="tag tag-outline">Outdated</span>
      <span v-if="root.resolved" class="secondary"><Icon name="check" :size="12" /> Resolved by {{ root.resolved_by ? nameOf(root.resolved_by) : "someone" }}</span>
      <span class="spacer" />
      <button v-if="root.resolved" type="button" class="link-button" :aria-expanded="open" @click="open = !open">{{ open ? "Hide" : "Show" }}</button>
    </header>
    <template v-if="open">
      <pre v-if="showPath && code.length" class="hunk mono small" aria-label="The lines it is about"><span v-for="(l, n) in code" :key="n" :class="{ add: l.startsWith('+'), del: l.startsWith('-') }">{{ l }}
</span></pre>
      <article v-for="c in comments" :key="c.id" :id="`rc-${c.id}`" class="rc">
        <div class="rc-head small">
          <Avatar :name="nameOf(c.author)" :src="c.author.avatar_url" :size="16" />
          <Byline :who="c.author" />
          <span class="muted"><RelTime :at="c.created_at" /><template v-if="c.edited_at"> · edited</template></span>
          <span class="spacer" />
          <template v-if="editing !== c.id">
            <button v-if="c.viewer_can.edit" type="button" class="link-button" @click="((editing = c.id), (edited = c.body))">Edit</button>
            <template v-if="c.viewer_can.delete">
              <button v-if="confirming !== c.id" type="button" class="link-button" @click="confirming = c.id">Delete</button>
              <button v-else type="button" class="link-button text-danger" :disabled="busy" @click="emit('remove', c)">Delete it</button>
            </template>
          </template>
        </div>
        <form v-if="editing === c.id" class="edit" @submit.prevent="(emit('edit', c, edited), (editing = ''))">
          <label :for="`rce-${c.id}`" class="sr-only">Edit the comment</label>
          <MarkdownInput :id="`rce-${c.id}`" v-model="edited" rows="3" />
          <div class="form-actions">
            <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !edited.trim()">Save</button>
            <button type="button" class="btn btn-small" @click="editing = ''">Cancel</button>
          </div>
        </form>
        <SafeHtml v-else-if="c.body_html" :html="c.body_html" />
        <p v-else class="plain">{{ c.body }}</p>
        <div v-if="c.suggestion" class="suggestion small">
          <template v-if="c.suggestion.applied_commit_sha"><Icon name="check" :size="12" class="text-success" /> Suggestion applied in <span class="mono">{{ c.suggestion.applied_commit_sha.slice(0, 10) }}</span></template>
          <button v-else-if="c.suggestion.applicable && canApply" type="button" class="btn btn-small" :disabled="busy" @click="emit('apply', c)">Apply suggestion</button>
          <span v-else-if="!c.pending" class="muted">This suggestion can't be applied as the branch is now.</span>
        </div>
      </article>
      <form v-if="canReply && !root.pending" class="reply" @submit.prevent="reply">
        <label :for="`rr-${root.id}`" class="sr-only">Reply</label>
        <MarkdownInput :id="`rr-${root.id}`" v-model="draft" rows="2" placeholder="Reply" />
        <div class="form-actions">
          <button type="submit" class="btn btn-small" :disabled="busy || !draft.trim()">Reply</button>
          <button v-if="root.viewer_can.resolve" type="button" class="btn btn-small" :disabled="busy" @click="emit('resolve', root, !root.resolved)">
            {{ root.resolved ? "Unresolve" : "Resolve conversation" }}
          </button>
        </div>
      </form>
    </template>
  </div>
</template>

<style scoped>
.thread {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
  max-width: 860px;
  padding: var(--space-3);
  border: var(--border-width) solid var(--color-border-default);
  border-radius: var(--radius-default);
  background: var(--color-surface-page);
}

.thread-head,
.rc-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.spacer {
  flex: 1;
}

.rc {
  display: flex;
  flex-direction: column;
  gap: var(--space-1);
  padding-bottom: var(--space-2);
  border-bottom: var(--border-width) solid var(--color-border-subtle);
}

.suggestion {
  display: flex;
  align-items: center;
  gap: var(--space-1);
}

.hunk {
  margin: 0;
  padding: var(--space-2);
  overflow-x: auto;
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-default);
}

.plain {
  margin: 0;
  white-space: pre-wrap;
}

.mono {
  font-family: var(--font-mono);
}

.reply,
.edit {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.link-button {
  padding: 0;
  border: 0;
  background: none;
  color: var(--color-text-link);
  font: inherit;
  cursor: pointer;
}

.link-button.text-danger {
  color: var(--color-danger-text);
}
</style>
