<script setup lang="ts">
// An issue's or pull request's chat thread, beside its comments
// (docs/design/chat.md). Messages arrive over the sync socket as they're
// written; writes go over REST. Chat is not the record: "Quote in a
// comment" puts a message where decisions belong. Hidden when the org's
// chat is off, or you turned chat off in your settings.
import { computed, nextTick, onBeforeUnmount, ref, watch } from "vue";
import { api } from "@/api/client";
import type { ReactionContent } from "@/api/types";
import Avatar from "@/components/Avatar.vue";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import { nameOf } from "@/lib/byline";
import { chatSettings, follow, loadChatSettings, mergeMessage, sendsOn, type ChatMessage, type Follow } from "@/lib/chat";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import Reactions from "./Reactions.vue";

const props = defineProps<{ repo: RepoRef; number: number }>();
const emit = defineEmits<{ copied: [] }>();

type ThreadState = { conversation_id: string; enabled: boolean; last_pos: number; read_pos: number; unread: number; viewer_can: { write: boolean; moderate: boolean } };
const thread = ref<ThreadState>();
const messages = ref<ChatMessage[]>([]);
const more = ref(false);
const draft = ref("");
const replyTo = ref<ChatMessage>();
const editing = ref<{ id: string; body: string }>();
const error = ref("");
const busy = ref(false);
const list = ref<HTMLElement>();
let feed: Follow | undefined;

const path = () => ({ owner: props.repo.owner, repo: props.repo.repo, number: props.number });
const shown = computed(() => !!thread.value?.enabled && chatSettings.value !== undefined && !chatSettings.value.chat_off);
const unread = computed(() => (thread.value ? Math.max(thread.value.last_pos - thread.value.read_pos, 0) : 0));

async function load() {
  feed?.close();
  feed = undefined;
  error.value = "";
  try {
    await loadChatSettings();
    thread.value = await call(api.GET("/repos/{owner}/{repo}/issues/{number}/chat", { params: { path: path() } }));
    if (!thread.value.enabled || chatSettings.value?.chat_off) return;
    const page = await call(api.GET("/repos/{owner}/{repo}/issues/{number}/chat/messages", { params: { path: path(), query: { render: "html", limit: 30 } } }));
    messages.value = page.items;
    more.value = !!page.more;
    feed = follow([thread.value.conversation_id], (e) => {
      if (e.type === "message" && e.message) void arrived(e.message);
      if (e.type === "read" && thread.value && e.read_pos !== undefined) thread.value.read_pos = Math.max(thread.value.read_pos, e.read_pos);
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
      const page = await call(
        api.GET("/repos/{owner}/{repo}/issues/{number}/chat/messages", { params: { path: path(), query: { render: "html", after: m.pos - 1, limit: 1 } } }),
      );
      got = page.items[0] ?? m;
    } catch {
      // keep the plain copy
    }
  }
  const atEnd = !list.value || list.value.scrollHeight - list.value.scrollTop - list.value.clientHeight < 40;
  messages.value = mergeMessage(messages.value, got);
  if (thread.value) thread.value.last_pos = Math.max(thread.value.last_pos, got.pos);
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
    const page = await call(
      api.GET("/repos/{owner}/{repo}/issues/{number}/chat/messages", { params: { path: path(), query: { render: "html", before: first.pos, limit: 30 } } }),
    );
    messages.value = [...page.items, ...messages.value];
    more.value = !!page.more;
  } catch (e) {
    error.value = failure(e);
  }
}

async function markRead() {
  const t = thread.value;
  if (!t || document.visibilityState !== "visible" || t.read_pos >= t.last_pos) return;
  try {
    const r = await call(api.PUT("/repos/{owner}/{repo}/issues/{number}/chat/read", { params: { path: path() }, body: { pos: t.last_pos } }));
    t.read_pos = r.pos;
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
    const m = await call(
      api.POST("/repos/{owner}/{repo}/issues/{number}/chat/messages", {
        params: { path: path(), query: { render: "html" } },
        body: { body, ...(replyTo.value ? { reply_to: replyTo.value.id } : {}) },
      }),
    );
    draft.value = "";
    replyTo.value = undefined;
    messages.value = mergeMessage(messages.value, m);
    if (thread.value) thread.value.last_pos = Math.max(thread.value.last_pos, m.pos);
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
    const m = await call(
      api.PATCH("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}", {
        params: { path: { ...path(), message_id: ed.id }, query: { render: "html" } },
        body: { body: ed.body },
      }),
    );
    messages.value = mergeMessage(messages.value, m);
    editing.value = undefined;
  });
}

function remove(m: ChatMessage) {
  void act(async () => {
    await call(api.DELETE("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}", { params: { path: { ...path(), message_id: m.id } } }));
    messages.value = mergeMessage(messages.value, { ...m, deleted: true, body: "", body_html: "" });
  });
}

function react(m: ChatMessage, content: ReactionContent, on: boolean) {
  void act(async () => {
    const p = { params: { path: { ...path(), message_id: m.id } } };
    const r = on
      ? await call(api.POST("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}/reactions", { ...p, body: { content } }))
      : await call(api.DELETE("/repos/{owner}/{repo}/issues/{number}/chat/messages/{message_id}/reactions/{content}", { params: { path: { ...p.params.path, content } } }));
    messages.value = mergeMessage(messages.value, { ...m, reactions: r });
  });
}

function quote(m: ChatMessage) {
  void act(async () => {
    await call(api.POST("/repos/{owner}/{repo}/issues/{number}/chat/copy", { params: { path: path() }, body: { messages: [m.id] } }));
    emit("copied");
  });
}

const visible = () => void markRead();
document.addEventListener("visibilitychange", visible);
onBeforeUnmount(() => {
  feed?.close();
  document.removeEventListener("visibilitychange", visible);
});
watch(() => [props.repo.owner, props.repo.repo, props.number], load, { immediate: true });
</script>

<template>
  <section v-if="shown && thread" class="side-section chat" aria-labelledby="s-chat">
    <h2 id="s-chat" class="title">Chat<span v-if="unread" class="counter" :aria-label="`${unread} unread`">{{ unread }}</span></h2>
    <div ref="list" class="messages" role="log" aria-live="polite" aria-labelledby="s-chat">
      <button v-if="more" type="button" class="link-button small" @click="earlier">Earlier messages</button>
      <p v-if="!messages.length" class="small secondary">Nothing yet. Chat is for quick back-and-forth; decisions go in comments.</p>
      <article v-for="m in messages" :id="`chat-${m.pos}`" :key="m.id" class="message">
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
          <Reactions :counts="m.reactions.counts" :viewer="m.reactions.viewer" :can-react="thread.viewer_can.write" @toggle="(c, on) => react(m, c, on)" />
          <div class="row-actions small">
            <button v-if="thread.viewer_can.write" type="button" class="link-button" @click="replyTo = m">Reply</button>
            <button v-if="m.viewer_can.edit" type="button" class="link-button" @click="editing = { id: m.id, body: m.body }">Edit</button>
            <button v-if="m.viewer_can.delete" type="button" class="link-button" @click="remove(m)">Delete</button>
            <button v-if="thread.viewer_can.write" type="button" class="link-button" @click="quote(m)">Quote in a comment</button>
          </div>
        </template>
      </article>
    </div>
    <form v-if="thread.viewer_can.write" class="composer stack-sm" @submit.prevent="send">
      <p v-if="replyTo" class="small secondary">
        Replying to {{ nameOf(replyTo.author) }}
        <button type="button" class="link-button" aria-label="Stop replying" @click="replyTo = undefined"><Icon name="x" /></button>
      </p>
      <label for="chat-draft" class="sr-only">Message</label>
      <textarea id="chat-draft" v-model="draft" class="input" rows="2" maxlength="16384" placeholder="Message" :disabled="busy" @keydown="keydown" />
      <div class="row-actions">
        <button type="submit" class="btn btn-small btn-primary" :disabled="busy || !draft.trim()">Send</button>
        <span class="small secondary">{{ chatSettings?.enter_sends === false ? "Ctrl+Enter sends" : "Enter sends, Shift+Enter for a new line" }}</span>
      </div>
    </form>
    <p v-if="error" class="small text-danger" role="alert">{{ error }}</p>
  </section>
</template>

<style scoped>
.chat {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.title {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

.counter {
  margin-left: var(--space-2);
}

.messages {
  max-height: 28rem;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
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
