<script setup lang="ts">
// Your settings: a menu of the sections, and the section. Signed out, it
// asks you to sign in. Only people have settings beyond the appearance:
// bots and agents have no keys, tokens or email of their own to manage here.
import { computed } from "vue";
import { useRoute } from "vue-router";
import Avatar from "@/components/Avatar.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { ownerLink } from "@/lib/links";
import { ApiError } from "@/lib/load";
import { session } from "@/lib/session";

const route = useRoute();
const all = [
  { name: "user-settings", label: "Profile", icon: "person", people: false },
  { name: "user-appearance", label: "Appearance", icon: "eye", people: false },
  { name: "user-email", label: "Email notifications", icon: "inbox", people: true },
  { name: "user-chat", label: "Chat", icon: "comment-discussion", people: true },
  { name: "user-keys", label: "SSH and GPG keys", icon: "key", people: true },
  { name: "user-tokens", label: "API tokens", icon: "code", people: true },
  { name: "user-git", label: "Git over HTTPS", icon: "git-branch", people: true },
  { name: "user-sessions", label: "Sessions", icon: "globe", people: true },
  { name: "user-passkeys", label: "Passkeys", icon: "passkey-fill", people: true },
  { name: "user-security", label: "Security", icon: "shield", people: true },
  { name: "user-issue-types", label: "Issue types and fields", icon: "issue-opened", people: true },
  { name: "user-saved-replies", label: "Saved replies", icon: "reply", people: true },
  { name: "user-reports", label: "Your reports", icon: "alert", people: true },
  { name: "user-deleted", label: "Deleted repositories", icon: "trash", people: true },
] as const;
const sections = computed(() => all.filter((s) => !s.people || session.user?.kind === "user"));
const allowed = computed(() => sections.value.some((s) => s.name === route.name));
const signIn = new ApiError(401, undefined);
const denied = new ApiError(403, { title: "Forbidden", detail: "Only people have this setting." });
</script>

<template>
  <div class="container page stack">
    <Loading v-if="session.user === undefined" />
    <ErrorState v-else-if="!session.user" :error="session.error ?? signIn" />
    <template v-else>
      <header class="head">
        <Avatar :name="session.user.login" :src="session.user.avatar_url" :size="32" :square="session.user.kind !== 'user'" />
        <h1 class="h1">
          <RouterLink :to="ownerLink(session.user.login)" class="link-plain">{{ session.user.display_name || session.user.login }}</RouterLink>
          <span class="muted"> · Settings</span>
        </h1>
      </header>
      <div class="settings-layout">
        <nav class="settings-nav" aria-label="Your settings">
          <RouterLink
            v-for="s in sections"
            :key="s.name"
            :to="{ name: s.name }"
            :class="{ on: route.name === s.name }"
            :aria-current="route.name === s.name ? 'page' : undefined"
          >
            <Icon :name="s.icon" />{{ s.label }}
          </RouterLink>
        </nav>
        <div class="settings-main">
          <RouterView v-if="allowed" />
          <ErrorState v-else :error="denied" />
        </div>
      </div>
    </template>
  </div>
</template>

<style scoped>
.head {
  display: flex;
  align-items: center;
  gap: var(--space-3);
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}
</style>
