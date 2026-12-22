<script setup lang="ts">
// Git over HTTPS: a short-lived token to use as the password, for reading
// or also pushing, for every repository you can reach or only some.
// Nothing is kept: make one when you need it.
import { reactive, ref } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { ApiError, call } from "@/lib/load";
import { failure } from "@/lib/mutate";

const form = reactive({ access: "write" as "read" | "write", ttl: 3600, repos: "" });
const lifetimes = [
  { s: 900, l: "15 minutes" },
  { s: 3600, l: "1 hour" },
  { s: 4 * 3600, l: "4 hours" },
  { s: 8 * 3600, l: "8 hours" },
];
const fresh = ref<components["schemas"]["GitToken"] | null>(null);
const copied = ref("");
const busy = ref(false);
const error = ref("");
async function ids(names: string[]): Promise<string[]> {
  return Promise.all(
    names.map(async (n) => {
      const [owner, repo] = n.split("/");
      if (!owner || !repo) throw new Error(`“${n}” isn't owner/name.`);
      try {
        return (await call(api.GET("/repos/{owner}/{repo}", { params: { path: { owner, repo } } }))).id;
      } catch (e) {
        if (e instanceof ApiError && e.status === 404) throw new Error(`No repository ${n} that you can see.`);
        throw e;
      }
    }),
  );
}
async function mint() {
  busy.value = true;
  error.value = "";
  try {
    const names = form.repos.split(/[\s,]+/).filter(Boolean);
    const repositories = names.length ? await ids(names) : [];
    fresh.value = await call(
      api.POST("/user/git-tokens", { body: { access: form.access, ttl_seconds: form.ttl, ...(repositories.length ? { repositories } : {}) } }),
    );
    copied.value = "";
  } catch (e) {
    error.value = e instanceof Error && !(e instanceof ApiError) ? e.message : failure(e);
  } finally {
    busy.value = false;
  }
}
async function copy(what: string, text: string) {
  await navigator.clipboard.writeText(text);
  copied.value = what;
}
</script>

<template>
  <div class="container page narrow stack">
    <h1 class="h1">Git over HTTPS</h1>
    <p class="secondary intro">
      Make a token when you need one and use it as git's password; it lasts at most 8 hours and is shown only once. It can do no more than you
      can: the git server asks Hagane about every fetch and push.
    </p>

    <section v-if="fresh" class="box fresh" role="status" aria-labelledby="gt-new-h">
      <h2 id="gt-new-h" class="box-header h"><Icon name="key" />Copy the token now</h2>
      <div class="pad stack-sm">
        <p class="small">It works until <RelTime :at="fresh.expires_at" />. When git asks:</p>
        <div class="field-row">
          <label for="gt-user" class="label-col small strong">Username</label>
          <input id="gt-user" :value="fresh.username" class="input mono grow" readonly @focus="($event.target as HTMLInputElement).select()" />
          <button type="button" class="btn" aria-label="Copy the username" @click="copy('user', fresh.username)"><Icon name="copy" />{{ copied === "user" ? "Copied" : "Copy" }}</button>
        </div>
        <div class="field-row">
          <label for="gt-token" class="label-col small strong">Password</label>
          <input id="gt-token" :value="fresh.token" class="input mono grow" readonly @focus="($event.target as HTMLInputElement).select()" />
          <button type="button" class="btn" aria-label="Copy the token" @click="copy('token', fresh.token)"><Icon name="copy" />{{ copied === "token" ? "Copied" : "Copy" }}</button>
        </div>
        <p class="small secondary">Any user name works; git's credential helpers want the one above.</p>
        <p><button type="button" class="btn btn-small" @click="fresh = null">Done</button></p>
      </div>
    </section>

    <form class="box" aria-labelledby="gt-h" @submit.prevent="mint">
      <h2 id="gt-h" class="box-header h">New token</h2>
      <fieldset class="pad stack-sm plain" :disabled="busy">
        <div class="field">
          <span class="label">Access</span>
          <label class="choice">
            <input v-model="form.access" type="radio" name="gt-access" value="write" />
            <span>Fetch and push</span>
          </label>
          <label class="choice">
            <input v-model="form.access" type="radio" name="gt-access" value="read" />
            <span>Fetch only</span>
          </label>
        </div>
        <div class="field">
          <label for="gt-ttl">Lasts</label>
          <select id="gt-ttl" v-model.number="form.ttl" class="input narrow-input">
            <option v-for="x in lifetimes" :key="x.s" :value="x.s">{{ x.l }}</option>
          </select>
        </div>
        <div class="field">
          <label for="gt-repos">Only these repositories <span class="muted">(optional)</span></label>
          <input id="gt-repos" v-model="form.repos" class="input mono" placeholder="acme/widgets, acme/site" autocomplete="off" spellcheck="false" />
          <p class="help small secondary">owner/name, separated by commas or spaces. Empty: every repository you can reach.</p>
        </div>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary">Create token</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.narrow {
  max-width: 760px;
}

.h1 {
  margin: 0;
  font-size: var(--font-size-h2);
  font-weight: normal;
}

.intro {
  margin: 0;
}

.h {
  display: flex;
  align-items: center;
  gap: var(--space-2);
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

.label {
  font-weight: var(--font-weight-semibold);
}

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  font-weight: normal;
}

.narrow-input {
  max-width: 200px;
}

.fresh {
  background: var(--color-surface-inset);
}

.label-col {
  width: 80px;
}

.grow {
  flex: 1;
  min-width: 0;
}
</style>
