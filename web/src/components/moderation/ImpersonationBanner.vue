<script setup lang="ts">
// The banner on every page while an admin sees Hagane as someone else
// (docs/design/impersonation-and-abuse.md): whom, why, read-only or not,
// how long is left, and End, which goes back to being yourself.
import { computed, onBeforeUnmount, onMounted, ref } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import { done, failure } from "@/lib/mutate";
import { timeLeft } from "@/lib/overrides";
import { session } from "@/lib/session";

const imp = computed(() => session.user?.impersonation);
const now = ref(Date.now());
let tick: ReturnType<typeof setInterval> | undefined;
onMounted(() => {
  tick = setInterval(() => {
    now.value = Date.now();
    // It ends on its own: load again as yourself.
    if (imp.value && Date.parse(imp.value.ends_at) <= now.value) window.location.assign("/");
  }, 30_000);
});
onBeforeUnmount(() => clearInterval(tick));

const busy = ref(false);
const error = ref("");
async function end() {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/user/impersonation"));
    // A full load drops every cached answer that was theirs.
    window.location.assign("/");
  } catch (e) {
    error.value = failure(e);
    busy.value = false;
  }
}
</script>

<template>
  <div v-if="imp && session.user" class="impersonating" role="status" aria-live="polite">
    <div class="inner">
      <Icon name="eye" />
      <span class="grow">
        <strong>You're seeing Hagane as {{ session.user.login }}</strong>
        ({{ imp.mode === "act" ? "you can act as them" : "read-only" }}, {{ timeLeft(imp.ends_at, now) }}). Reason: <q>{{ imp.reason }}</q>.
        They've been told, and everything you do is audited as you.
      </span>
      <span v-if="error" class="err" role="alert">{{ error }}</span>
      <button type="button" class="btn btn-small" :disabled="busy" @click="end">End impersonation</button>
    </div>
  </div>
</template>

<style scoped>
.impersonating {
  background: var(--color-surface-chrome);
  border-bottom: var(--border-width) solid var(--color-danger-text);
  color: var(--color-danger-text);
}

.inner {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 8px 16px;
}

.grow {
  flex: 1;
  min-width: 0;
}

.err {
  font-weight: 600;
}
</style>
