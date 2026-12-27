<script setup lang="ts">
// One comment, or an issue's opening post: who and when, the rendered body,
// reactions, and edit and delete for those who may.
import { ref } from "vue";
import type { PrincipalRef, ReactionContent } from "@/api/types";
import MarkdownInput from "@/components/MarkdownInput.vue";
import Avatar from "@/components/Avatar.vue";
import Byline from "@/components/Byline.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import { nameOf } from "@/lib/byline";
import Reactions from "./Reactions.vue";
import ConfidentialTag from "./ConfidentialTag.vue";
import EditHistory from "./EditHistory.vue";
import type { components } from "@/api/schema";

const props = defineProps<{
  id: string;
  author: PrincipalRef;
  at: string;
  edited?: string | null | undefined;
  body: string;
  html?: string | undefined;
  reactions: { counts: Record<string, number>; viewer: ReactionContent[] };
  canEdit: boolean;
  canDelete: boolean;
  canReact: boolean;
  badge?: string;
  busy?: boolean;
  /** A confidential comment: marked so that nobody quotes it in public. */
  confidential?: boolean;
  /** Its earlier versions, shown from "edited"; remove deletes one's text. */
  history?: { load: () => Promise<components["schemas"]["IssueEdit"][]>; remove?: ((id: string) => Promise<void>) | undefined } | undefined;
}>();
const showHistory = ref(false);
const emit = defineEmits<{ save: [body: string]; remove: []; react: [content: ReactionContent, on: boolean] }>();
const editing = ref(false);
const draft = ref("");
const confirming = ref(false);
function edit() {
  draft.value = props.body;
  editing.value = true;
}
function save() {
  emit("save", draft.value);
  editing.value = false;
}
</script>

<template>
  <article :id="id" class="comment box" :class="{ internal: confidential }">
    <header class="box-header head">
      <Avatar :name="nameOf(author)" :src="author.avatar_url" :size="20" />
      <Byline :who="author" />
      <span v-if="author.kind !== 'user'" class="tag tag-outline">{{ author.kind }}</span>
      <span v-if="author.on_behalf_of" class="muted small">for {{ author.on_behalf_of }}</span>
      <span class="muted small"><RelTime :at="at" /><template v-if="edited"> · <button v-if="history" type="button" class="link-button" :aria-expanded="showHistory" @click="showHistory = !showHistory">edited</button><template v-else>edited</template></template></span>
      <span v-if="badge" class="tag tag-outline">{{ badge }}</span>
      <ConfidentialTag v-if="confidential" comment />
      <span class="spacer" />
      <template v-if="!editing">
        <button v-if="canEdit" type="button" class="btn btn-small" @click="edit">Edit</button>
        <template v-if="canDelete">
          <button v-if="!confirming" type="button" class="btn btn-small" @click="confirming = true">Delete</button>
          <template v-else>
            <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="emit('remove')">Delete it</button>
            <button type="button" class="btn btn-small" @click="confirming = false">Keep</button>
          </template>
        </template>
      </template>
    </header>
    <EditHistory v-if="showHistory && history" :load="history.load" :remove="history.remove" />
    <div class="body">
      <form v-if="editing" class="edit" @submit.prevent="save">
        <label :for="`${id}-edit`" class="sr-only">Edit the text</label>
        <MarkdownInput :id="`${id}-edit`" v-model="draft" rows="8" />
        <div class="form-actions">
          <button type="submit" class="btn btn-primary btn-small" :disabled="busy || !draft.trim()">Save</button>
          <button type="button" class="btn btn-small" @click="editing = false">Cancel</button>
        </div>
      </form>
      <SafeHtml v-else-if="html" :html="html" />
      <p v-else-if="!body.trim()" class="muted"><em>No description.</em></p>
      <p v-else class="plain">{{ body }}</p>
      <Reactions :counts="reactions.counts" :viewer="reactions.viewer" :can-react="canReact" @toggle="(c, on) => emit('react', c, on)" />
    </div>
  </article>
</template>

<style scoped>
.internal {
  border-color: var(--color-attention-text);
}
.head {
  gap: var(--space-2);
  flex-wrap: wrap;
}

.spacer {
  flex: 1;
}

.link-button {
  padding: 0;
  color: inherit;
  font: inherit;
  text-decoration: underline;
  background: none;
  border: 0;
  cursor: pointer;
}

.body {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  padding: var(--space-4);
  background: var(--color-surface-box-body);
  border-radius: 0 0 var(--radius-default) var(--radius-default);
}

.plain {
  white-space: pre-wrap;
}

.edit {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}
</style>
