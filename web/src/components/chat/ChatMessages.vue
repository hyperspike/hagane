<script setup lang="ts">
// A conversation's messages and composer, whichever kind it is: an issue's
// thread beside its comments (ChatPanel.vue) or a channel's page. Messages
// arrive over the sync socket as they're written; writes go over REST
// through ops. The per-message slot adds actions, such as quoting a
// thread's message in a comment.
import { nextTick, onBeforeUnmount, ref, watch } from "vue";
import type { ReactionContent } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import Reactions from "@/components/issues/Reactions.vue";
import ChatBudgetRaise from "@/components/chat/ChatBudgetRaise.vue";
import { nameOf } from "@/lib/byline";
import { agentTaskLink } from "@/lib/links";
import { chatSettings, follow, mergeMessage, sendsOn, type ChatMessage, type Follow } from "@/lib/chat";
import type { ChatOps } from "@/lib/chatops";
import { failure } from "@/lib/mutate";

const props = defineProps<{ ops: ChatOps; conversationId: string; canWrite: boolean; lastPos: number; readPos: number; label: string; tall?: boolean }>();
const emit = defineEmits<{ positions: [last: number, read: number] }>();

const messages = ref<ChatMessage[]>([]);
const more = ref(false);
const draft = ref("");
const replyTo = ref<ChatMessage>();
/** owner/name as a route's repo. */
const repoOf = (full: string) => {
  const [owner = "", repo = ""] = full.split("/");
  return { owner, repo };
};
const editing = ref<{ id: string; body: string }>();
const error = ref("");
const busy = ref(false);
const list = ref<HTMLElement>();
const uploading = ref("");
const picker = ref<HTMLInputElement>();
const composer = ref<HTMLTextAreaElement>();

// Files are attached by the button, pasted or dropped, where the
// conversation keeps them (ops.upload): each puts its link in the draft.
async function attach(files: File[]) {
  const up = props.ops.upload;
  if (!up || !files.length || uploading.value) return;
  error.value = "";
  try {
    for (const f of files) {
      uploading.value = f.name;
      const md = await up(f);
      const at = composer.value?.selectionStart ?? draft.value.length;
      const head = draft.value.slice(0, at);
      const now = `${head}${head && !/\s$/.test(head) ? " " : ""}${md}\n`;
      draft.value = now + draft.value.slice(at);
      await nextTick();
      composer.value?.setSelectionRange(now.length, now.length);
    }
  } catch (e) {
    error.value = failure(e);
  } finally {
    uploading.value = "";
  }
}
const takes = (d: DataTransfer | null) => !!props.ops.upload && !!d?.types.includes("Files");
function onPaste(e: ClipboardEvent) {
  // A spreadsheet's cells come as text and a picture of them: keep the text.
  if (!takes(e.clipboardData) || e.clipboardData!.types.includes("text/plain")) return;
  e.preventDefault();
  void attach([...e.clipboardData!.files]);
}
function onDrop(e: DragEvent) {
  if (!takes(e.dataTransfer)) return;
  e.preventDefault();
  void attach([...e.dataTransfer!.files]);
}
function onPick(e: Event) {
  const el = e.target as HTMLInputElement;
  void attach([...(el.files ?? [])]);
  el.value = "";
}
const last = ref(0);
const read = ref(0);
let feed: Follow | undefined;

function tell() {
  emit("positions", last.value, read.value);
}

async function load() {
  feed?.close();
  feed = undefined;
  error.value = "";
  last.value = props.lastPos;
  read.value = props.readPos;
  messages.value = [];
  try {
    const page = await props.ops.page({ limit: 30 });
    messages.value = page.items;
    more.value = !!page.more;
    feed = follow([props.conversationId], (e) => {
      if (e.type === "message" && e.message) void arrived(e.message);
      if (e.type === "read" && e.read_pos !== undefined) {
        read.value = Math.max(read.value, e.read_pos);
        tell();
      }
    });
    await toEnd();
    void markRead();
  } catch (e) {
    error.value = failure(e);
  }
}

// A message as the socket tells it has no HTML: read it again rendered.
async function arrived(m: ChatMessage) {
  let got = m;
  if (!m.deleted) {
    try {
      got = (await props.ops.page({ after: m.pos - 1, limit: 1 })).items[0] ?? m;
    } catch {
      // keep the plain copy
    }
  }
  const atEnd = !list.value || list.value.scrollHeight - list.value.scrollTop - list.value.clientHeight < 40;
  messages.value = mergeMessage(messages.value, got);
  last.value = Math.max(last.value, got.pos);
  tell();
  if (atEnd) {
    await toEnd();
    void markRead();
  }
}

async function toEnd() {
  await nextTick();
  if (list.value) list.value.scrollTop = list.value.scrollHeight;
}

async function earlier() {
  const first = messages.value[0];
  if (!first) return;
  try {
    const page = await props.ops.page({ before: first.pos, limit: 30 });
    messages.value = [...page.items, ...messages.value];
    more.value = !!page.more;
  } catch (e) {
    error.value = failure(e);
  }
}

async function markRead() {
  if (document.visibilityState !== "visible" || read.value >= last.value) return;
  try {
    read.value = await props.ops.read(last.value);
    tell();
  } catch {
    // the marker is a convenience: try again on the next message
  }
}

async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

function send() {
  const body = draft.value;
  if (!body.trim()) return;
  void act(async () => {
    const m = await props.ops.post(body, replyTo.value?.id);
    draft.value = "";
    replyTo.value = undefined;
    messages.value = mergeMessage(messages.value, m);
    last.value = Math.max(last.value, m.pos);
    read.value = Math.max(read.value, m.pos);
    tell();
    await toEnd();
  });
}

function keydown(e: KeyboardEvent) {
  if (sendsOn(e, chatSettings.value?.enter_sends ?? true)) {
    e.preventDefault();
    send();
  }
}

function saveEdit() {
  const ed = editing.value;
  if (!ed || !ed.body.trim()) return;
  void act(async () => {
    messages.value = mergeMessage(messages.value, await props.ops.edit(ed.id, ed.body));
    editing.value = undefined;
  });
}

function remove(m: ChatMessage) {
  void act(async () => {
    await props.ops.remove(m.id);
    messages.value = mergeMessage(messages.value, { ...m, deleted: true, body: "", body_html: "" });
  });
}

function react(m: ChatMessage, content: ReactionContent, on: boolean) {
  void act(async () => {
    messages.value = mergeMessage(messages.value, { ...m, reactions: await props.ops.react(m.id, content, on) });
  });
}

const visible = () => void markRead();
document.addEventListener("visibilitychange", visible);
onBeforeUnmount(() => {
  feed?.close();
  document.removeEventListener("visibilitychange", visible);
});
watch(() => props.conversationId, load, { immediate: true });
</script>

<template>
  <div class="chat-messages">
    <div ref="list" class="messages" :class="{ tall }" role="log" aria-live="polite" :aria-label="label">
      <button v-if="more" type="button" class="link-button small" @click="earlier">Earlier messages</button>
      <p v-if="!messages.length" class="small secondary"><slot name="empty">Nothing yet.</slot></p>
      <article v-for="m in messages" :id="`chat-${m.pos}`" :key="m.id" class="message" :class="{ notice: m.notice }">
        <p v-if="m.notice && !m.deleted" class="small secondary">
          <Icon name="info" /> <strong>Hagane</strong> <RelTime :at="m.created_at" />: {{ m.body }}
          <ChatBudgetRaise v-if="m.budget" :budget="m.budget" />
          <button v-if="m.viewer_can.delete" type="button" class="link-button" @click="remove(m)">Delete</button>
        </p>
        <template v-else>
        <header class="small">
          <Avatar :name="m.author?.login ?? 'ghost'" :src="m.author?.avatar_url" :size="16" />
          <strong>{{ nameOf(m.author) }}</strong>
          <RelTime :at="m.created_at" class="secondary" />
          <span v-if="m.edits" class="secondary">· edited</span>
        </header>
        <p v-if="m.reply_to" class="reply small secondary">
          <a :href="`#chat-${m.reply_to.pos}`">↩ {{ nameOf(m.reply_to.author) }}</a>: {{ m.reply_to.excerpt || "deleted" }}
        </p>
        <p v-if="m.deleted" class="small secondary"><em>Deleted.</em></p>
        <form v-else-if="editing?.id === m.id" class="stack-sm" @submit.prevent="saveEdit">
          <label :for="`ce-${m.id}`" class="sr-only">Edit your message</label>
          <textarea :id="`ce-${m.id}`" v-model="editing.body" class="input" rows="2" maxlength="16384" />
          <div class="row-actions">
            <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Save</button>
            <button type="button" class="btn btn-small" @click="editing = undefined">Cancel</button>
          </div>
        </form>
        <template v-else>
          <SafeHtml v-if="m.body_html && chatSettings?.inline_images !== false" :html="m.body_html" class="body" />
          <p v-else class="body plain">{{ m.body }}</p>
          <Reactions :counts="m.reactions.counts" :viewer="m.reactions.viewer" :can-react="canWrite" @toggle="(c, on) => react(m, c, on)" />
          <div class="row-actions small">
            <button v-if="canWrite && !m.notice" type="button" class="link-button" @click="replyTo = m">Reply</button>
            <button v-if="m.viewer_can.edit" type="button" class="link-button" @click="editing = { id: m.id, body: m.body }">Edit</button>
            <button v-if="m.viewer_can.delete" type="button" class="link-button" @click="remove(m)">Delete</button>
            <slot name="actions" :message="m" />
          </div>
          <p v-if="m.agent_task" class="small secondary">
            Started
            <RouterLink :to="agentTaskLink(repoOf(m.agent_task.repository), m.agent_task.number)">{{ m.agent_task.repository }} task {{ m.agent_task.number }}</RouterLink>
          </p>
        </template>
        </template>
      </article>
    </div>
    <form v-if="canWrite" class="composer stack-sm" @submit.prevent="send">
      <p v-if="replyTo" class="small secondary">
        Replying to {{ nameOf(replyTo.author) }}
        <button type="button" class="link-button" aria-label="Stop replying" @click="replyTo = undefined"><Icon name="x" /></button>
      </p>
      <label :for="`chat-draft-${conversationId}`" class="sr-only">Message</label>
      <textarea
        :id="`chat-draft-${conversationId}`"
        ref="composer"
        v-model="draft"
        class="input"
        rows="2"
        maxlength="16384"
        placeholder="Message"
        :disabled="busy"
        @keydown="keydown"
        @paste="onPaste"
        @dragover="(e) => takes(e.dataTransfer) && e.preventDefault()"
        @drop="onDrop"
      />
      <div class="row-actions">
        <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !!uploading || !draft.trim()">Send</button>
        <template v-if="ops.upload">
          <input ref="picker" type="file" multiple hidden @change="onPick" />
          <button type="button" class="btn btn-small" :disabled="busy || !!uploading" @click="picker?.click()"><Icon name="paperclip" />Attach files</button>
          <span role="status" class="small secondary">{{ uploading ? `Uploading ${uploading}…` : "" }}</span>
        </template>
        <span class="small secondary">{{ chatSettings?.enter_sends === false ? "Ctrl+Enter sends" : "Enter sends, Shift+Enter for a new line" }}</span>
      </div>
    </form>
    <slot name="readonly" />
    <p v-if="error" class="small text-danger" role="alert">{{ error }}</p>
  </div>
</template>

<style scoped>
.chat-messages {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.messages {
  max-height: 28rem;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.messages.tall {
  max-height: 60vh;
}

.message header {
  display: flex;
  align-items: center;
  gap: var(--space-1);
}

.message .body {
  margin: var(--space-1) 0 0;
  overflow-wrap: anywhere;
}

.plain {
  white-space: pre-wrap;
}

.reply {
  margin: var(--space-1) 0 0;
  padding-left: var(--space-2);
  border-left: 2px solid var(--color-border-default);
}

.row-actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-2);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.composer p {
  margin: 0;
}
</style>
