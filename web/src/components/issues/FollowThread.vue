<script setup lang="ts">
// Whether you hear of this issue or pull request, for its sidebar. Showing
// the page marks its notification read, as far as it went when it loaded.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import type { RepoRef } from "@/lib/links";
import { call } from "@/lib/load";
import { callSettled, failure } from "@/lib/mutate";
import { refreshUnread } from "@/lib/notifications";

type Level = "default" | "subscribed" | "muted";
const props = defineProps<{ repo: RepoRef; number: number; id: string }>();
const level = ref<Level>();
const busy = ref(false);
const error = ref("");
const path = () => ({ ...props.repo, number: props.number });
const help: Record<Level, string> = {
  default: "You hear of it as the repository's setting says.",
  subscribed: "You hear of all that happens here.",
  muted: "You hear of nothing here, even when you're mentioned.",
};
watch(
  () => props.id,
  async (id) => {
    level.value = undefined;
    try {
      const s = await call(api.GET("/repos/{owner}/{repo}/issues/{number}/subscription", { params: { path: path() } }));
      if (id !== props.id) return;
      level.value = s.level;
      if (s.notification !== "unread" || !s.notified_at) return;
      await callSettled(api.PATCH("/user/notifications/{notification_id}", { params: { path: { notification_id: id } }, body: { state: "read", seen: s.notified_at } }));
      void refreshUnread(true);
    } catch {
      // The page is what matters; without this there is no control.
    }
  },
  { immediate: true },
);
async function set(e: Event) {
  const el = e.target as HTMLSelectElement;
  busy.value = true;
  error.value = "";
  try {
    level.value = (await callSettled(api.PUT("/repos/{owner}/{repo}/issues/{number}/subscription", { params: { path: path() }, body: { level: el.value as Level } }))).level;
  } catch (x) {
    error.value = failure(x);
    el.value = level.value ?? "default";
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <section v-if="level" class="side-section" aria-labelledby="s-follow">
    <h2 id="s-follow" class="h2"><label for="ft-level">Notifications</label></h2>
    <select id="ft-level" class="input input-small" :value="level" :disabled="busy" aria-describedby="ft-help" @change="set">
      <option value="default">Default</option>
      <option value="subscribed">Subscribed</option>
      <option value="muted">Muted</option>
    </select>
    <p id="ft-help" class="small muted">{{ help[level] }}</p>
    <p v-if="error" class="small text-danger" role="alert">{{ error }}</p>
  </section>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-sm);
  font-weight: var(--font-weight-semibold);
}

p {
  margin: 0;
}
</style>
