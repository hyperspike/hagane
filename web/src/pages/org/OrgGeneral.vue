<script setup lang="ts">
// Org settings › General: its name, what its email says, its chat and how
// long chat is kept, and deleting it.
import { ref } from "vue";
import OrgChat from "@/components/settings/OrgChat.vue";
import OrgChatRetention from "@/components/settings/OrgChatRetention.vue";
import OrgEmail from "@/components/settings/OrgEmail.vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import { ownerLink } from "@/lib/links";
import { call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login, org, can } = useOrg();
const router = useRouter();
const name = ref(org.data?.name ?? "");
const naming = ref({ busy: false, error: "", saved: false });
async function rename() {
  naming.value = { busy: true, error: "", saved: false };
  try {
    org.data = await call(api.PATCH("/orgs/{org}", { params: { path: { org: login.value } }, body: { name: name.value.trim() } }));
    name.value = org.data.name ?? "";
    naming.value.saved = true;
  } catch (e) {
    naming.value.error = failure(e);
  } finally {
    naming.value.busy = false;
  }
}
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
      <form v-if="can('org.profile.write')" class="pad stack-sm" @submit.prevent="rename">
        <div class="field">
          <label for="og-name">Display name</label>
          <input id="og-name" v-model="name" class="input" maxlength="255" :placeholder="login" />
          <p class="help small secondary">Shown instead of <span class="mono">{{ login }}</span> where there's room. Leave it empty for none.</p>
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="naming.busy || name.trim() === (org.data?.name ?? '')">Save</button>
          <span v-if="naming.saved" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="naming.error" class="text-danger" role="alert">{{ naming.error }}</p>
        <p class="small secondary">Change its picture on <RouterLink :to="ownerLink(login)">its page</RouterLink>.</p>
      </form>
      <div v-else class="pad">
        <p class="secondary">Its name and picture are changed by its owners.</p>
      </div>
    </section>
    <OrgEmail v-if="can('org.email.write')" :org="login" />
    <OrgChat v-if="can('org.channels.admin')" :org="login" />
    <OrgChatRetention v-if="can('org.channels.admin')" :org="login" />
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
