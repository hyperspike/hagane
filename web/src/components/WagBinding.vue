<script setup lang="ts">
// An org agent's or bot's outside agent (docs/design/wag.md): the agent
// on another platform that trades workload authorization grants for its
// 15-minute tokens. Shows the binding and its trust-boundary taint;
// whoever manages the agent or bot binds, unbinds and clears the taint.
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { call } from "@/lib/load";
import { done, failure } from "@/lib/mutate";

type Binding = components["schemas"]["WagBinding"];
const props = defineProps<{ kind: "agent" | "bot"; org: string; login: string; binding?: Binding | null | undefined; canManage: boolean }>();
const emit = defineEmits<{ changed: [] }>();

const path = computed(() => ({ org: props.org, login: props.login }));
const editing = ref(false);
const form = reactive({ issuer: "https://", agent_id: "", scopes: "", repositories: "" });
watch(
  () => props.binding,
  (b) =>
    Object.assign(form, {
      issuer: b?.issuer ?? "https://",
      agent_id: b?.agent_id ?? "",
      scopes: (b?.scopes ?? []).join(" "),
      repositories: (b?.repositories ?? []).join(" "),
    }),
  { immediate: true },
);
const busy = ref(false);
const error = ref("");
async function act(f: () => Promise<unknown>) {
  busy.value = true;
  error.value = "";
  try {
    await f();
    emit("changed");
    return true;
  } catch (e) {
    error.value = failure(e);
    return false;
  } finally {
    busy.value = false;
  }
}
const words = (s: string) => s.split(/[\s,]+/).filter(Boolean);
async function bind() {
  const body = {
    issuer: form.issuer.trim(),
    agent_id: form.agent_id.trim(),
    ...(words(form.scopes).length ? { scopes: words(form.scopes) } : {}),
    ...(words(form.repositories).length ? { repositories: words(form.repositories) } : {}),
  };
  const ok = await act(() =>
    props.kind === "agent"
      ? call(api.PUT("/orgs/{org}/agents/{login}/wag", { params: { path: path.value }, body }))
      : call(api.PUT("/orgs/{org}/bots/{login}/wag", { params: { path: path.value }, body })),
  );
  if (ok) editing.value = false;
}
async function unbind() {
  if (!confirm(`Unbind ${props.login} from its outside agent? The tokens it holds stop working at once.`)) return;
  await act(() =>
    props.kind === "agent"
      ? done(api.DELETE("/orgs/{org}/agents/{login}/wag", { params: { path: path.value } }))
      : done(api.DELETE("/orgs/{org}/bots/{login}/wag", { params: { path: path.value } })),
  );
}
const clearTaint = () =>
  act(() =>
    props.kind === "agent"
      ? done(api.DELETE("/orgs/{org}/agents/{login}/wag/taint", { params: { path: path.value } }))
      : done(api.DELETE("/orgs/{org}/bots/{login}/wag/taint", { params: { path: path.value } })),
  );
</script>

<template>
  <section class="box" aria-labelledby="wag-h">
    <h2 id="wag-h" class="box-header h">Outside agent</h2>
    <div class="pad stack-sm">
      <p class="small secondary">
        An agent on another platform (Claude Managed Agents, or another that signs workload authorization grants) may call Hagane as {{ login }}, with tokens that
        last 15 minutes and are never stored anywhere. The enterprise must trust the platform's issuer.
      </p>
      <template v-if="binding && !editing">
        <dl class="facts small">
          <dt>Issuer</dt>
          <dd class="mono">{{ binding.issuer }}</dd>
          <dt>Agent</dt>
          <dd class="mono">{{ binding.agent_id }}<template v-if="binding.nickname"> ({{ binding.nickname }})</template></dd>
          <template v-if="binding.sub">
            <dt>Subject</dt>
            <dd class="mono">{{ binding.sub }}</dd>
          </template>
          <dt>Scopes</dt>
          <dd>{{ binding.scopes?.length ? binding.scopes.join(", ") : "Any it holds" }}</dd>
          <dt>Repositories</dt>
          <dd>{{ binding.repositories?.length ? binding.repositories.join(", ") : "Any it may work on" }}</dd>
        </dl>
        <div v-if="binding.taint" class="taint small" role="status">
          <Icon name="alert" :size="14" class="text-attention" />
          <p class="grow">
            Today it read untrusted content (<span class="mono">{{ binding.taint.untrusted }}</span>)<template v-if="binding.taint.owners">
              and non-public data of {{ binding.taint.owners }} {{ binding.taint.owners === 1 ? "owner" : "owners" }}</template
            >. All its sessions share this, so its writes where more people would see them wait for approval until
            <RelTime :at="binding.taint.until" />.
          </p>
          <button v-if="canManage" type="button" class="btn btn-small" :disabled="busy" @click="clearTaint">Clear</button>
        </div>
        <p v-if="canManage" class="field-row">
          <button type="button" class="btn" :disabled="busy" @click="editing = true">Change</button>
          <button type="button" class="btn btn-danger" :disabled="busy" @click="unbind">Unbind</button>
        </p>
      </template>
      <p v-else-if="!canManage" class="small">Not bound to an outside agent.</p>
      <p v-else-if="!editing"><button type="button" class="btn" @click="editing = true"><Icon name="plus" />Bind an outside agent</button></p>
      <form v-if="editing" class="stack-sm" aria-label="Bind an outside agent" @submit.prevent="bind">
        <fieldset class="stack-sm plain" :disabled="busy">
          <div class="field">
            <label :for="`wag-iss-${kind}`">Issuer</label>
            <input :id="`wag-iss-${kind}`" v-model="form.issuer" type="url" class="input mono" required pattern="https://.*" autocomplete="off" spellcheck="false"
              placeholder="https://identity.anthropic.com/issuers/iss_…" />
            <p class="help small secondary">The platform's issuer URL for your organization there, as the enterprise trusts it.</p>
          </div>
          <div class="field">
            <label :for="`wag-agent-${kind}`">Agent ID</label>
            <input :id="`wag-agent-${kind}`" v-model="form.agent_id" class="input mono narrow-input" required maxlength="255" autocomplete="off" spellcheck="false" />
            <p class="help small secondary">Its <span class="mono">agent_id</span> on the platform. An outside agent is bound to one agent or bot at most.</p>
          </div>
          <div class="field">
            <label :for="`wag-scopes-${kind}`">Scopes, at most</label>
            <input :id="`wag-scopes-${kind}`" v-model="form.scopes" class="input mono" autocomplete="off" spellcheck="false" placeholder="Any it holds" />
          </div>
          <div class="field">
            <label :for="`wag-repos-${kind}`">Repositories, at most</label>
            <input :id="`wag-repos-${kind}`" v-model="form.repositories" class="input mono" autocomplete="off" spellcheck="false" placeholder="Any it may work on" />
            <p class="help small secondary">Separated by spaces. They narrow what {{ login }} may do; they never add to it.</p>
          </div>
          <p v-if="binding" class="small text-attention"><Icon name="alert" :size="12" /> Changing the binding revokes the tokens it holds now.</p>
          <div class="field-row">
            <button type="submit" class="btn btn-primary">{{ binding ? "Save" : "Bind" }}</button>
            <button type="button" class="btn" @click="editing = false">Cancel</button>
          </div>
        </fieldset>
      </form>
      <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    </div>
  </section>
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
  padding: 0;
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

.facts {
  display: grid;
  grid-template-columns: max-content 1fr;
  gap: var(--space-1) var(--space-3);
  margin: 0;
}

.facts dt {
  font-weight: var(--font-weight-semibold);
}

.facts dd {
  margin: 0;
  min-width: 0;
}

.taint {
  display: flex;
  align-items: flex-start;
  gap: var(--space-2);
  padding: var(--space-3);
  border: var(--border-width) solid var(--color-border-subtle);
  border-radius: var(--radius-default);
}

.grow {
  flex: 1;
  min-width: 0;
}

.mono {
  word-break: break-all;
}

.narrow-input {
  max-width: 360px;
}
</style>
