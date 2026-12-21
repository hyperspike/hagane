<script setup lang="ts">
// A new organization in your enterprise, which you then own. Enterprise
// owners may make them.
import { computed, reactive } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import { ownerLink } from "@/lib/links";
import { ApiError, call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { session } from "@/lib/session";

const router = useRouter();
const form = reactive({ login: "", name: "", busy: false, error: "", forbidden: false });
const valid = computed(() => /^[A-Za-z0-9][A-Za-z0-9._-]{0,38}$/.test(form.login));
async function create() {
  form.busy = true;
  form.error = "";
  try {
    const o = await call(
      api.POST("/enterprises/{enterprise}/orgs", {
        params: { path: { enterprise: session.user!.enterprise } },
        body: { login: form.login, ...(form.name.trim() ? { name: form.name.trim() } : {}) },
      }),
    );
    await router.push(ownerLink(o.login));
  } catch (e) {
    form.forbidden = e instanceof ApiError && e.status === 403;
    form.error = form.forbidden ? "Only the enterprise's owners can make organizations." : failure(e);
  } finally {
    form.busy = false;
  }
}
</script>

<template>
  <div class="container page narrow">
    <form class="box" aria-labelledby="no-h" @submit.prevent="create">
      <h1 id="no-h" class="box-header h">New organization</h1>
      <fieldset class="pad stack-sm plain" :disabled="form.busy || !session.user">
        <p class="small secondary">
          An organization holds repositories, teams, bots and agents. It is made in your enterprise, <strong>{{ session.user?.enterprise }}</strong>, and you
          own it.
        </p>
        <div class="field">
          <label for="no-login">Name in URLs</label>
          <input id="no-login" v-model="form.login" class="input mono" required maxlength="39" autocomplete="off" spellcheck="false" />
          <p class="help small" :class="form.login && !valid ? 'text-danger' : 'secondary'">
            Letters, digits, ., _ and -, starting with a letter or digit; up to 39.
          </p>
        </div>
        <div class="field">
          <label for="no-name">Display name <span class="muted">(optional)</span></label>
          <input id="no-name" v-model="form.name" class="input" maxlength="255" />
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="form.busy || !valid">Create organization</button>
        </div>
        <p v-if="form.error" class="text-danger" role="alert">{{ form.error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.narrow {
  max-width: 640px;
}

.h {
  margin: 0;
  font-size: var(--font-size-lg);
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
</style>
