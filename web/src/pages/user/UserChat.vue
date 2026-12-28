<script setup lang="ts">
// Your settings › Chat: how chat behaves for you, on every device.
import { ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { chatSettings } from "@/lib/chat";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Settings = components["schemas"]["ChatSettings"];
const chosen = ref<Settings>({ enter_sends: true, inline_images: true, chat_off: false, direct_from: "orgs" });
const saved = useLoad(
  () => "chat",
  async () => {
    const s = await call(api.GET("/user/chat/settings"));
    chosen.value = { ...s, chat_reasons: [...(s.chat_reasons ?? [])] };
    return s;
  },
);
type Reason = components["schemas"]["NotificationReason"];
const ROUTABLE: { reason: Reason; label: string }[] = [
  { reason: "mention", label: "You're mentioned" },
  { reason: "team_mention", label: "A team of yours is mentioned" },
  { reason: "direct", label: "Direct messages" },
  { reason: "review_requested", label: "Your review is requested" },
  { reason: "assigned", label: "You're assigned" },
  { reason: "access", label: "You're given access: to an organization, a team, a repository or an agent" },
  { reason: "channel", label: "@channel in your channels" },
  { reason: "here", label: "@here in your channels" },
  { reason: "author", label: "Activity on what you opened" },
  { reason: "participating", label: "Activity where you took part" },
  { reason: "subscribed", label: "Activity on what you subscribed to" },
  { reason: "watching", label: "Activity in repositories you watch" },
  { reason: "security", label: "Security advisories and vulnerability reports of repositories you manage" },
];
const form = ref({ busy: false, error: "", done: false });
async function save() {
  form.value = { busy: true, error: "", done: false };
  try {
    saved.data = await call(api.PUT("/user/chat/settings", { body: chosen.value }));
    chatSettings.value = saved.data;
    form.value.done = true;
  } catch (e) {
    form.value.error = failure(e);
  } finally {
    form.value.busy = false;
  }
}

// The people you blocked (CH3): only you see them.
type Block = components["schemas"]["ChatBlock"];
const blocks = useLoad(
  () => "chat-blocks",
  async () => (await call(api.GET("/user/blocks"))).items as Block[],
);
const blocking = ref({ login: "", busy: false, error: "" });
async function setBlock(login: string, on: boolean) {
  blocking.value = { ...blocking.value, busy: true, error: "" };
  try {
    const p = { params: { path: { login } } };
    await call(on ? api.PUT("/user/blocks/{login}", p) : api.DELETE("/user/blocks/{login}", p));
    blocks.data = (await call(api.GET("/user/blocks"))).items;
    if (on) blocking.value.login = "";
  } catch (e) {
    blocking.value.error = failure(e);
  } finally {
    blocking.value.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <h2 class="title">Chat</h2>
    <ErrorState v-if="saved.error" :error="saved.error" />
    <Loading v-else-if="!saved.data" />
    <form v-else class="box" aria-labelledby="uc-h" @submit.prevent="save">
      <h3 id="uc-h" class="box-header h">Chat in issues and pull requests</h3>
      <fieldset class="pad stack-sm plain" :disabled="form.busy">
        <label class="choice">
          <input v-model="chosen.enter_sends" type="checkbox" />
          <span>Enter sends a message<span class="help small secondary">Otherwise Ctrl+Enter sends, and Enter starts a new line.</span></span>
        </label>
        <label class="choice">
          <input v-model="chosen.inline_images" type="checkbox" />
          <span>Show images in messages<span class="help small secondary">Otherwise only links to them.</span></span>
        </label>
        <label class="choice">
          <input v-model="chosen.chat_off" type="checkbox" />
          <span>Hide chat<span class="help small secondary">Issues and pull requests show only their comments. Others can still message in their threads.</span></span>
        </label>
        <fieldset class="plain stack-sm">
          <legend class="choice-legend">Who may message you directly</legend>
          <label class="choice">
            <input v-model="chosen.direct_from" type="radio" value="orgs" />
            <span>People who share an organization with you<span class="help small secondary">Anyone else of your enterprise sends an invitation you accept or decline.</span></span>
          </label>
          <label class="choice">
            <input v-model="chosen.direct_from" type="radio" value="enterprise" />
            <span>Anyone in your enterprise</span>
          </label>
          <label class="choice">
            <input v-model="chosen.direct_from" type="radio" value="nobody" />
            <span>Nobody at once<span class="help small secondary">Everyone sends an invitation first. Agents and bots never message you directly.</span></span>
          </label>
        </fieldset>
        <fieldset class="plain stack-sm">
          <legend class="choice-legend">What your Hagane conversation shows</legend>
          <p class="help small secondary">Your inbox has everything. These also show in your Hagane conversation, at the top of your chat list.</p>
          <label v-for="r in ROUTABLE" :key="r.reason" class="choice">
            <input v-model="chosen.chat_reasons" type="checkbox" :value="r.reason" />
            <span>{{ r.label }}</span>
          </label>
        </fieldset>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary">Save</button>
          <span v-if="form.done" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
      </fieldset>
    </form>
    <section class="box" aria-labelledby="ub-h">
      <h3 id="ub-h" class="box-header h">Blocked people</h3>
      <div class="pad stack-sm">
        <p class="small secondary">
          Someone you block can't start a direct conversation with you or add you to one, can't write in the direct conversations you share, and
          their messages there are hidden from you. They aren't told. Threads and channels are unchanged.
        </p>
        <ErrorState v-if="blocks.error" :error="blocks.error" />
        <Loading v-else-if="!blocks.data" />
        <template v-else>
          <p v-if="!blocks.data.length" class="small secondary">You haven't blocked anyone.</p>
          <ul v-else class="blocks">
            <li v-for="b in blocks.data" :key="b.user.login" class="block-row">
              <RouterLink :to="`/${b.user.login}`">{{ b.user.login }}</RouterLink>
              <button type="button" class="btn btn-small" :disabled="blocking.busy" @click="setBlock(b.user.login, false)">Unblock</button>
            </li>
          </ul>
        </template>
        <form class="block-row" @submit.prevent="setBlock(blocking.login.replace(/^@/, '').trim(), true)">
          <label for="ub-login" class="sr-only">Login to block</label>
          <input id="ub-login" v-model="blocking.login" class="input input-small" placeholder="login" :disabled="blocking.busy" />
          <button type="submit" class="btn btn-small" :disabled="blocking.busy || !blocking.login.trim()">Block</button>
        </form>
        <p v-if="blocking.error" class="text-danger" role="alert">{{ blocking.error }}</p>
      </div>
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}
.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.stack-sm p {
  margin: 0;
}

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  font-weight: normal;
}

.help {
  display: block;
}

.choice-legend {
  padding: 0;
  font-weight: var(--font-weight-semibold);
}

.blocks {
  list-style: none;
  margin: 0;
  padding: 0;
}

.block-row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
</style>
