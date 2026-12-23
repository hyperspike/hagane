<script setup lang="ts">
// Actions secrets and variables. A secret's value goes in and never comes
// back out: you can replace or remove it. A variable's value is shown and
// edited in place. Runs from forks and other untrusted runs get neither.
import { reactive, ref } from "vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { NAME, type ValuesScope } from "@/lib/actionsValues";
import { useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const props = defineProps<{ scope: ValuesScope; scopeKey: string }>();
const round = ref(0);
const secrets = useLoad(() => `${props.scopeKey}#s${round.value}`, () => props.scope.secrets());
const variables = useLoad(() => `${props.scopeKey}#v${round.value}`, () => props.scope.variables());

type Kind = "secret" | "variable";
const form = reactive({ kind: "" as Kind | "", name: "", value: "", replacing: false });
const error = ref("");
const busy = ref(false);
function open(kind: Kind, name = "", value = "") {
  Object.assign(form, { kind, name, value, replacing: !!name });
  error.value = "";
}
const close = () => (form.kind = "");
async function save() {
  error.value = "";
  const name = form.name.trim();
  if (!NAME.test(name)) return void (error.value = "A name is letters, digits and _, and doesn't start with a digit.");
  busy.value = true;
  try {
    await (form.kind === "secret" ? props.scope.putSecret(name, form.value) : props.scope.putVariable(name, form.value));
    close();
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const listError = ref("");
async function remove(kind: Kind, name: string) {
  if (!confirm(`Remove the ${kind} ${name}? Workflows that use it will get an empty value.`)) return;
  listError.value = "";
  try {
    await (kind === "secret" ? props.scope.deleteSecret(name) : props.scope.deleteVariable(name));
    round.value++;
  } catch (e) {
    listError.value = failure(e);
  }
}
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Secrets and variables</h2>
      <p class="secondary small intro">
        Workflows read them as <span class="mono">${{ "{{" }} secrets.NAME }}</span> and <span class="mono">${{ "{{" }} vars.NAME }}</span>. Only trusted runs get them: not runs from
        forks or other untrusted changes.
        <template v-if="scope.noun === 'organization'">A repository's own secret or variable wins over the organization's of the same name.</template>
        <template v-else-if="scope.noun === 'environment'">Only jobs deploying to this environment get them, once their deployment is approved; they win over the repository's of the same name.</template>
      </p>
    </div>
    <p v-if="listError" class="text-danger" role="alert">{{ listError }}</p>

    <form v-if="form.kind" class="box" :aria-label="form.replacing ? `Replace ${form.name}` : `New ${form.kind}`" @submit.prevent="save">
      <h3 class="box-header hh">{{ form.replacing ? (form.kind === "secret" ? `Replace ${form.name}` : `Edit ${form.name}`) : `New ${form.kind}` }}</h3>
      <fieldset class="pad plain stack-sm" :disabled="busy">
        <div v-if="!form.replacing" class="field">
          <label for="av-name">Name</label>
          <input id="av-name" v-model="form.name" class="input mono" required maxlength="255" autocomplete="off" spellcheck="false" placeholder="DEPLOY_TOKEN" @input="form.name = form.name.toUpperCase()" />
        </div>
        <div class="field">
          <label for="av-value">Value</label>
          <textarea id="av-value" v-model="form.value" class="input mono" rows="4" maxlength="49152" spellcheck="false" :autocomplete="form.kind === 'secret' ? 'off' : undefined" />
          <p v-if="form.kind === 'secret'" class="help small secondary">Sealed in the secret store; nobody, you included, can read it back. Logs show it as ***.</p>
        </div>
        <div class="field-row">
          <button type="submit" class="btn btn-primary">{{ form.replacing ? "Save" : `Add ${form.kind}` }}</button>
          <button type="button" class="btn" @click="close">Cancel</button>
        </div>
        <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
      </fieldset>
    </form>

    <section class="box" aria-labelledby="av-s-h">
      <div class="box-header bar">
        <h3 id="av-s-h" class="hh"><Icon name="lock" /> Secrets</h3>
        <button type="button" class="btn btn-small" @click="open('secret')"><Icon name="plus" />New secret</button>
      </div>
      <ErrorState v-if="secrets.error" :error="secrets.error" />
      <Loading v-else-if="!secrets.data" />
      <p v-else-if="!secrets.data.length" class="box-empty">No secrets.</p>
      <ul v-else class="list">
        <li v-for="s in secrets.data" :key="s.name" class="row">
          <span class="mono strong grow">{{ s.name }}</span>
          <span class="small secondary">Updated <RelTime :at="s.updated_at" /></span>
          <button type="button" class="btn btn-small" :aria-label="`Replace ${s.name}`" @click="open('secret', s.name)"><Icon name="pencil" />Replace</button>
          <button type="button" class="btn btn-small btn-danger" :aria-label="`Remove ${s.name}`" @click="remove('secret', s.name)"><Icon name="trash" /></button>
        </li>
      </ul>
    </section>

    <section class="box" aria-labelledby="av-v-h">
      <div class="box-header bar">
        <h3 id="av-v-h" class="hh"><Icon name="code" /> Variables</h3>
        <button type="button" class="btn btn-small" @click="open('variable')"><Icon name="plus" />New variable</button>
      </div>
      <ErrorState v-if="variables.error" :error="variables.error" />
      <Loading v-else-if="!variables.data" />
      <p v-else-if="!variables.data.length" class="box-empty">No variables.</p>
      <ul v-else class="list">
        <li v-for="v in variables.data" :key="v.name" class="row">
          <span class="mono strong name">{{ v.name }}</span>
          <span class="mono small secondary grow ellipsis val" :title="v.value">{{ v.value }}</span>
          <button type="button" class="btn btn-small" :aria-label="`Edit ${v.name}`" @click="open('variable', v.name, v.value)"><Icon name="pencil" />Edit</button>
          <button type="button" class="btn btn-small btn-danger" :aria-label="`Remove ${v.name}`" @click="remove('variable', v.name)"><Icon name="trash" /></button>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}

.hh {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin: 0;
  font-size: var(--font-size-base);
}

.bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
}

.pad {
  padding: var(--space-3) var(--space-4);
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

.list {
  list-style: none;
  margin: 0;
  padding: 0;
}

.row {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  padding: var(--space-2) var(--space-4);
}

.row + .row {
  border-top: var(--border-width) solid var(--color-border-subtle);
}

.grow {
  flex: 1;
  min-width: 0;
}

.name {
  flex: none;
  max-width: 40%;
}

.val {
  text-align: left;
}
</style>
