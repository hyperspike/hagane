<script setup lang="ts">
// Which of your notifications are mailed to you too, by why you got them.
import { ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

type Reason = components["schemas"]["NotificationReason"];
const reasons: { key: Reason; label: string }[] = [
  { key: "mention", label: "Someone mentions you" },
  { key: "team_mention", label: "Someone mentions a team of yours" },
  { key: "direct", label: "Someone writes to you in a direct conversation" },
  { key: "review_requested", label: "Your review is asked for, or a team of yours" },
  { key: "assigned", label: "You're assigned" },
  { key: "channel", label: "Someone pages a channel you're in with @channel" },
  { key: "author", label: "Something happens in what you opened" },
  { key: "participating", label: "Something happens in what you take part in" },
  { key: "subscribed", label: "Something happens in what you subscribed to" },
  { key: "watching", label: "Something happens in a repository you watch" },
];
const chosen = ref<Reason[]>([]);
const settings = useLoad(
  () => "email",
  async () => {
    const s = await call(api.GET("/user/notifications/email"));
    chosen.value = s.reasons;
    return s;
  },
);
const form = ref({ busy: false, error: "", done: false });
async function save() {
  form.value = { busy: true, error: "", done: false };
  try {
    settings.data = await call(api.PUT("/user/notifications/email", { body: { reasons: chosen.value } }));
    form.value.done = true;
  } catch (e) {
    form.value.error = failure(e);
  } finally {
    form.value.busy = false;
  }
}
</script>

<template>
  <div class="stack">
    <h2 class="title">Email notifications</h2>
    <ErrorState v-if="settings.error" :error="settings.error" />
    <Loading v-else-if="!settings.data" />
    <template v-else>
      <p v-if="!settings.data.enabled" class="intro secondary">This server doesn't send email. What you choose here applies once it does.</p>
      <p v-else-if="settings.data.address" class="intro secondary">
        They go to <strong>{{ settings.data.address }}</strong>, the address your sign-in provider gives. To change it, change it there.
      </p>
      <p v-else class="intro secondary">Your sign-in provider gives no verified address for you, so nothing is mailed. Ask an administrator to add one there.</p>

      <form class="box" aria-labelledby="em-h" @submit.prevent="save">
        <h2 id="em-h" class="box-header h">Email me when</h2>
        <fieldset class="pad stack-sm plain" :disabled="form.busy">
          <label v-for="r in reasons" :key="r.key" class="choice">
            <input v-model="chosen" type="checkbox" :value="r.key" />
            <span>{{ r.label }}</span>
          </label>
          <p class="small secondary">
            Everything still goes to your <RouterLink :to="{ name: 'inbox' }">notifications</RouterLink>. What you read there within two minutes isn't mailed.
          </p>
          <div class="form-actions">
            <button type="submit" class="btn btn-primary">Save</button>
            <span v-if="form.done" class="small text-success" role="status">Saved.</span>
          </div>
          <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
        </fieldset>
      </form>
    </template>
  </div>
</template>

<style scoped>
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

.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}
</style>
