<script setup lang="ts">
// Your settings › Profile: your picture, which you change here, and your
// name, which comes from the identity provider.
import Avatar from "@/components/Avatar.vue";
import AvatarEditor from "@/components/AvatarEditor.vue";
import { withAvatar } from "@/lib/avatars";
import { ownerLink } from "@/lib/links";
import { session } from "@/lib/session";

function changed(url: string | undefined) {
  if (session.user) session.user = withAvatar(session.user, url);
}
</script>

<template>
  <div v-if="session.user" class="stack">
    <h2 class="title">Profile</h2>
    <section class="box" aria-labelledby="up-pic">
      <h3 id="up-pic" class="box-header h">Picture</h3>
      <div class="pad picture">
        <Avatar :name="session.user.login" :src="session.user.avatar_url" :size="96" :square="session.user.kind !== 'user'" />
        <div class="stack-sm">
          <AvatarEditor :target="{ kind: 'user' }" :has="!!session.user.avatar_url" @changed="changed" />
          <p class="small secondary">PNG, JPEG, GIF or WebP, up to 5 MiB. It's cropped to a square.</p>
        </div>
      </div>
    </section>
    <section class="box" aria-labelledby="up-acc">
      <h3 id="up-acc" class="box-header h">Account</h3>
      <div class="pad stack-sm">
        <dl class="facts">
          <dt>Username</dt>
          <dd class="mono">{{ session.user.login }}</dd>
          <dt>Name</dt>
          <dd>
            <template v-if="session.user.display_name">{{ session.user.display_name }}</template>
            <span v-else class="muted">None given</span>
          </dd>
          <dt>Enterprise</dt>
          <dd class="mono">{{ session.user.enterprise }}</dd>
        </dl>
        <p v-if="session.user.kind === 'user'" class="small secondary">Your name comes from your identity provider. To change it, change it there.</p>
        <p class="small"><RouterLink :to="ownerLink(session.user.login)">See your profile as others do</RouterLink></p>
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

.pad p {
  margin: 0;
}

.picture {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.facts {
  display: grid;
  grid-template-columns: max-content minmax(0, 1fr);
  gap: var(--space-2) var(--space-4);
  margin: 0;
}

.facts dt {
  font-weight: var(--font-weight-semibold);
}

.facts dd {
  margin: 0;
  overflow-wrap: anywhere;
}
</style>
