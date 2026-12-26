<script setup lang="ts">
// Enterprise settings › Imports › connect a forge. GitHub: register an
// App there, so that no secret is ever pasted; or connect an App or a token
// that exists already. GitLab: a group's or a person's access token.
// Gitea and Forgejo: a person's token, on a server whose address is given.
import { computed, reactive, ref } from "vue";
import { useRouter } from "vue-router";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import { useEnterprise } from "@/lib/enterprise";
import { canRegister } from "@/lib/imports";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";

const { slug, can } = useEnterprise();
const router = useRouter();
const write = computed(() => can("enterprise.imports.write"));
const kind = ref<"github" | "gitlab" | "gitea" | "forgejo">("github");
const forges = {
  github: "GitHub",
  gitlab: "GitLab",
  gitea: "Gitea",
  forgejo: "Forgejo",
};
// Gitea and Forgejo have no address by default.
const own = computed(() => kind.value === "gitea" || kind.value === "forgejo");
const way = ref<"register" | "app" | "token">("register");
const glWay = ref<"oauth" | "token">("oauth");
const form = reactive({
  host: "",
  name: "",
  organization: "",
  app_id: undefined as number | undefined,
  private_key: "",
  token: "",
  client_id: "",
  client_secret: "",
});
const busy = ref(false);
const error = ref("");
const forge = computed(() => forges[kind.value]);
const host = computed(
  () =>
    form.host.trim() ||
    (own.value
      ? ""
      : kind.value === "gitlab"
        ? "https://gitlab.com"
        : "https://github.com"),
);
const how = computed(() =>
  own.value ? "token" : kind.value === "gitlab" ? glWay.value : way.value,
);
// What the OAuth application on GitLab must be given.
const redirect = computed(
  () =>
    `${location.origin}/enterprises/${encodeURIComponent(slug.value)}/settings/imports/gitlab`,
);

// GitLab's authorize page is left to; it sends the browser back to
// EnterpriseImportGitlab.vue.
async function authorize() {
  const r = await call(
    api.POST("/enterprises/{enterprise}/import-gitlab-oauth", {
      params: { path: { enterprise: slug.value } },
      body: {
        name: form.name.trim(),
        host: host.value,
        client_id: form.client_id.trim(),
        client_secret: form.client_secret.trim(),
      },
    }),
  );
  form.client_secret = "";
  if (
    !r.authorize_url.startsWith("https://") &&
    !r.authorize_url.startsWith("http://")
  )
    throw new Error("not a web address");
  location.assign(r.authorize_url);
}

// GitHub takes an App's description only as a form the browser posts. The
// page's CSP lets forms go to github.com, and nowhere else.
async function register() {
  const r = await call(
    api.POST("/enterprises/{enterprise}/import-github-app", {
      params: { path: { enterprise: slug.value } },
      body: {
        name: form.name.trim(),
        organization: form.organization.trim(),
        host: host.value,
      },
    }),
  );
  if (!r.action.startsWith("https://")) throw new Error("not an https address");
  const f = document.createElement("form");
  f.method = "post";
  f.action = r.action;
  const i = document.createElement("input");
  i.type = "hidden";
  i.name = "manifest";
  i.value = r.manifest;
  f.append(i);
  document.body.append(f);
  f.submit();
}
async function connect() {
  const c = await call(
    api.POST("/enterprises/{enterprise}/import-connections", {
      params: { path: { enterprise: slug.value } },
      body: {
        name: form.name.trim(),
        kind: kind.value,
        host: host.value,
        ...(how.value === "app"
          ? {
              auth: "app" as const,
              app_id: Number(form.app_id),
              private_key: form.private_key,
            }
          : { auth: "token" as const, token: form.token.trim() }),
      },
    }),
  );
  form.private_key = form.token = "";
  await router.replace({
    name: "enterprise-import",
    params: { enterprise: slug.value, id: c.id },
  });
}
async function submit() {
  busy.value = true;
  error.value = "";
  try {
    await (how.value === "register"
      ? register()
      : how.value === "oauth"
        ? authorize()
        : connect());
  } catch (e) {
    error.value = failure(e);
    busy.value = false;
    return;
  }
  // Registering, the browser is on its way to GitHub.
  if (how.value !== "register" && how.value !== "oauth") busy.value = false;
}
async function readKey(e: Event) {
  const f = (e.target as HTMLInputElement).files?.[0];
  if (f) form.private_key = await f.text();
}
</script>

<template>
  <div class="stack">
    <p class="back">
      <RouterLink
        :to="{ name: 'enterprise-imports', params: { enterprise: slug } }"
        class="small"
        ><Icon name="arrow-left" :size="12" /> Imports</RouterLink
      >
    </p>
    <form class="box" aria-labelledby="in-h" @submit.prevent="submit">
      <h2 id="in-h" class="box-header hh">Connect {{ forge }}</h2>
      <fieldset class="pad plain" :disabled="!write || busy">
        <fieldset class="plain ways">
          <legend class="sr-only">Forge</legend>
          <label class="choice"
            ><input v-model="kind" type="radio" value="github" />
            <span
              ><strong>GitHub</strong>github.com or GitHub Enterprise
              Server.</span
            ></label
          >
          <label class="choice"
            ><input v-model="kind" type="radio" value="gitlab" />
            <span
              ><strong>GitLab</strong>gitlab.com or your own GitLab.</span
            ></label
          >
          <label class="choice"
            ><input v-model="kind" type="radio" value="forgejo" />
            <span
              ><strong>Forgejo</strong>Codeberg, or your own Forgejo.</span
            ></label
          >
          <label class="choice"
            ><input v-model="kind" type="radio" value="gitea" />
            <span><strong>Gitea</strong>Your own Gitea.</span></label
          >
        </fieldset>
        <fieldset v-if="kind === 'gitlab'" class="plain ways">
          <legend class="sr-only">How to connect</legend>
          <label class="choice"
            ><input v-model="glWay" type="radio" value="oauth" />
            <span
              ><strong>Authorize an OAuth application</strong>Acts as you,
              renewed as it goes. Works on every plan.</span
            ></label
          >
          <label class="choice"
            ><input v-model="glWay" type="radio" value="token" />
            <span
              ><strong>Use an access token</strong>A group's or a person's,
              until it expires.</span
            ></label
          >
        </fieldset>
        <fieldset v-if="kind === 'github'" class="plain ways">
          <legend class="sr-only">How to connect</legend>
          <label class="choice"
            ><input v-model="way" type="radio" value="register" />
            <span
              ><strong>Make a GitHub App</strong>GitHub asks you to confirm. No
              secret to copy. Recommended.</span
            ></label
          >
          <label class="choice"
            ><input v-model="way" type="radio" value="app" />
            <span
              ><strong>Use an App you have</strong>With its ID and a private
              key.</span
            ></label
          >
          <label class="choice"
            ><input v-model="way" type="radio" value="token" />
            <span
              ><strong>Use an access token</strong>Reads what its owner can,
              until it expires.</span
            ></label
          >
        </fieldset>
        <div class="field">
          <label for="in-host">{{ forge }} address</label>
          <input
            id="in-host"
            v-model="form.host"
            type="url"
            class="input mono"
            maxlength="300"
            autocomplete="off"
            spellcheck="false"
            :required="own"
            :placeholder="host || 'https://git.example.com'"
          />
          <p
            v-if="how === 'register' && !canRegister(host)"
            class="help small text-attention"
          >
            This only works on github.com. For any other GitHub address, make
            the App there, then choose “Use an App you have”.
          </p>
        </div>
        <div class="field">
          <label for="in-name">Name</label>
          <input
            id="in-name"
            v-model="form.name"
            class="input"
            required
            :maxlength="how === 'register' ? 34 : 100"
            placeholder="Acme imports"
          />
          <p v-if="how === 'register'" class="help small secondary">
            The App's name too, which must be unlike any other on GitHub.
          </p>
        </div>
        <div v-if="how === 'register'" class="field">
          <label for="in-org">GitHub organization that will own the App</label>
          <input
            id="in-org"
            v-model="form.organization"
            class="input mono"
            required
            maxlength="39"
            autocomplete="off"
            spellcheck="false"
          />
          <p class="help small secondary">
            You must be able to manage its Apps. The App may only read: code,
            issues, pull requests and who wrote them.
          </p>
        </div>
        <template v-else-if="how === 'oauth'">
          <div class="field">
            <p class="small secondary">
              First make an application on GitLab, in your user settings, a
              group's settings, or (self-managed) the admin area, under
              Applications. Give it the redirect URI
              <code class="mono">{{ redirect }}</code> and the scopes
              <code>read_api</code> and <code>read_repository</code>, and leave
              it confidential. Your role must be Planner or above in what you
              import.
            </p>
          </div>
          <div class="field">
            <label for="in-cid">Application ID</label>
            <input
              id="in-cid"
              v-model="form.client_id"
              class="input mono"
              required
              maxlength="200"
              autocomplete="off"
              spellcheck="false"
            />
          </div>
          <div class="field">
            <label for="in-cs">Secret</label>
            <input
              id="in-cs"
              v-model="form.client_secret"
              type="password"
              class="input mono"
              required
              maxlength="500"
              autocomplete="off"
            />
            <p class="help small secondary">
              It is stored encrypted, and never shown again.
            </p>
          </div>
        </template>
        <template v-else-if="how === 'app'">
          <div class="field">
            <label for="in-id">App ID</label>
            <input
              id="in-id"
              v-model.number="form.app_id"
              type="number"
              min="1"
              class="input mono"
              required
            />
          </div>
          <div class="field">
            <label for="in-key">Private key file</label>
            <input
              id="in-key"
              type="file"
              accept=".pem"
              required
              @change="readKey"
            />
            <p class="help small secondary">
              The .pem file GitHub gave you. It is stored encrypted, and never
              shown again.
            </p>
          </div>
        </template>
        <div v-else class="field">
          <label for="in-token">Access token</label>
          <input
            id="in-token"
            v-model="form.token"
            type="password"
            class="input mono"
            required
            maxlength="1000"
            autocomplete="off"
          />
          <p v-if="kind === 'gitlab'" class="help small secondary">
            A group's access token, or a person's, with read_api and
            read_repository, and the Planner role or above in each project, so
            that GitLab shows its confidential issues and internal notes. It is
            stored encrypted, and never shown again.
          </p>
          <p v-else-if="own" class="help small secondary">
            A person's access token, made in their settings under Applications,
            with read access to repository, issue and user. It reads what they
            can. It is stored encrypted, and never shown again.
          </p>
          <p v-else class="help small secondary">
            Fine-grained, with read access to contents, issues, metadata and
            pull requests. It is stored encrypted, and never shown again.
          </p>
        </div>
        <div v-if="write" class="form-actions">
          <button
            type="submit"
            class="btn btn-primary"
            :disabled="how === 'register' && !canRegister(host)"
          >
            {{
              how === "register"
                ? busy
                  ? "Going to GitHub…"
                  : "Continue on GitHub"
                : how === "oauth"
                  ? busy
                    ? "Going to GitLab…"
                    : "Authorize on GitLab"
                  : busy
                    ? "Checking…"
                    : "Connect"
            }}
          </button>
        </div>
        <p v-if="error" class="text-danger err" role="alert">{{ error }}</p>
      </fieldset>
    </form>
  </div>
</template>

<style scoped>
.back,
.err {
  margin: 0;
}

.hh {
  margin: 0;
  font-size: var(--font-size-base);
}

.plain {
  margin: 0;
  border: 0;
  min-width: 0;
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.pad {
  padding: var(--space-4);
}

.ways {
  padding: 0;
  gap: var(--space-2);
}

.choice {
  font-weight: normal;
}
</style>
