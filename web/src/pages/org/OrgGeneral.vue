<script setup lang="ts">
// Org settings › General: where its picture is changed, and deleting it.
import { ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import { ownerLink } from "@/lib/links";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login, org, can } = useOrg();
const router = useRouter();
const confirming = ref(false);
const typed = ref("");
const busy = ref(false);
const error = ref("");
async function remove() {
  busy.value = true;
  error.value = "";
  try {
    await done(api.DELETE("/orgs/{org}", { params: { path: { org: login.value } } }));
    await router.push({ name: "home" });
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <div class="stack">
    <section class="box" aria-labelledby="og-h">
      <h2 id="og-h" class="box-header h">Profile</h2>
      <div class="pad">
        <p>
          <template v-if="can('org.profile.write')">Change the organization's picture on <RouterLink :to="ownerLink(login)">its page</RouterLink>.</template>
          <template v-else>Its picture is changed by those who manage its profile.</template>
          <span class="secondary"> Its name is set by the enterprise.</span>
        </p>
      </div>
    </section>
    <section v-if="can('org.delete')" class="box danger" aria-labelledby="od-h">
      <h2 id="od-h" class="box-header h">Delete this organization</h2>
      <div class="pad stack-sm">
        <p class="small secondary">
          Its repositories, bots and agents go with it, and their tokens stop at once. The enterprise's owners can restore it for a while; after that it is
          purged.
        </p>
        <p v-if="!confirming"><button type="button" class="btn btn-danger" @click="confirming = true">Delete {{ org.data?.login }}…</button></p>
        <form v-else class="stack-sm" @submit.prevent="remove">
          <label for="od-name">Type <strong class="mono">{{ org.data?.login }}</strong> to confirm</label>
          <input id="od-name" v-model="typed" class="input mono" autocomplete="off" spellcheck="false" />
          <div class="form-actions">
            <button type="submit" class="btn btn-danger" :disabled="busy || typed !== org.data?.login">Delete this organization</button>
            <button type="button" class="btn" @click="(confirming = false), (typed = '')">Cancel</button>
          </div>
        </form>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </div>
    </section>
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

.pad p {
  margin: 0;
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.danger {
  border-color: var(--color-danger-bg);
}
</style>
