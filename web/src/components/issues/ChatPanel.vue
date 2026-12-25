<script setup lang="ts">
// An issue's or pull request's chat thread, beside its comments
// (docs/design/chat.md). The messages are ChatMessages.vue's, as a
// channel's are. Chat is not the record: "Quote in a comment" puts a
// message where decisions belong. Hidden when the org's chat is off, or
// you turned chat off in your settings.
import { computed, ref, watch } from "vue";
import { api } from "@/api/client";
import ChatMessages from "@/components/chat/ChatMessages.vue";
import { chatSettings, loadChatSettings, type ChatMessage } from "@/lib/chat";
import { issueOps } from "@/lib/chatops";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ repo: RepoRef; number: number }>();
const emit = defineEmits<{ copied: [] }>();

type ThreadState = { conversation_id: string; enabled: boolean; last_pos: number; read_pos: number; unread: number; viewer_can: { write: boolean; moderate: boolean } };
const thread = ref<ThreadState>();
const error = ref("");
const ops = computed(() => issueOps(props.repo, props.number));

const path = () => ({ owner: props.repo.owner, repo: props.repo.repo, number: props.number });
const shown = computed(() => !!thread.value?.enabled && chatSettings.value !== undefined && !chatSettings.value.chat_off);
const unread = computed(() => (thread.value ? Math.max(thread.value.last_pos - thread.value.read_pos, 0) : 0));

async function load() {
  error.value = "";
  try {
    await loadChatSettings();
    thread.value = await call(api.GET("/repos/{owner}/{repo}/issues/{number}/chat", { params: { path: path() } }));
  } catch (e) {
    error.value = failure(e);
  }
}

function positions(last: number, read: number) {
  if (!thread.value) return;
  thread.value.last_pos = last;
  thread.value.read_pos = read;
}

async function quote(m: ChatMessage) {
  error.value = "";
  try {
    await call(api.POST("/repos/{owner}/{repo}/issues/{number}/chat/copy", { params: { path: path() }, body: { messages: [m.id] } }));
    emit("copied");
  } catch (e) {
    error.value = failure(e);
  }
}

watch(() => [props.repo.owner, props.repo.repo, props.number], load, { immediate: true });
</script>

<template>
  <section v-if="shown && thread" class="side-section chat" aria-labelledby="s-chat">
    <h2 id="s-chat" class="title">Chat<span v-if="unread" class="counter" :aria-label="`${unread} unread`">{{ unread }}</span></h2>
    <ChatMessages
      :ops="ops"
      :conversation-id="thread.conversation_id"
      :can-write="thread.viewer_can.write"
      :last-pos="thread.last_pos"
      :read-pos="thread.read_pos"
      label="Chat"
      @positions="positions"
    >
      <template #empty>Nothing yet. Chat is for quick back-and-forth; decisions go in comments.</template>
      <template #actions="{ message }">
        <button v-if="thread.viewer_can.write" type="button" class="link-button" @click="quote(message)">Quote in a comment</button>
      </template>
    </ChatMessages>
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
</style>
