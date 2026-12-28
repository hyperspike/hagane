<script setup lang="ts">
// A licence policy, the enterprise's or an org's (setOrgLicencePolicy,
// setEnterpriseLicencePolicy): rules that allow, flag or deny licences by
// SPDX id or expression, what to do with licences no rule names and with
// those not known, and dependencies it doesn't check. For an org, the
// enterprise's policy is shown beside it: both apply, the stricter wins.
import { ref, watch } from "vue";
import type { LicenceAction, LicencePolicy, LicencePolicyLayer, SetLicencePolicy } from "@/api/types";
import Icon from "@/components/Icon.vue";
import RelTime from "@/components/RelTime.vue";
import { failure } from "@/lib/mutate";

const props = defineProps<{ policy: LicencePolicy; level: "enterprise" | "org"; canWrite: boolean }>();
const emit = defineEmits<{ save: [body: SetLicencePolicy, done: (err?: unknown) => void]; remove: [done: (err?: unknown) => void] }>();

type Row = { licence: string; action: LicenceAction; note: string };
const rows = ref<Row[]>([]);
const unlisted = ref<LicenceAction>("allow");
const unknown = ref<LicenceAction>("allow");
const ignored = ref("");
const skipDev = ref(false);
watch(
  () => props.policy,
  (p) => {
    const l = p.policy;
    rows.value = (l?.rules ?? []).map((r) => ({ licence: r.licence, action: r.action, note: r.note ?? "" }));
    unlisted.value = l?.unlisted ?? "allow";
    unknown.value = l?.unknown ?? "allow";
    ignored.value = (l?.ignored ?? []).join("\n");
    skipDev.value = !!l?.skip_development;
  },
  { immediate: true },
);
const actions: { value: LicenceAction; label: string }[] = [
  { value: "allow", label: "Allow" },
  { value: "review", label: "Flag for review" },
  { value: "deny", label: "Deny" },
];
const label = (a: LicenceAction) => actions.find((x) => x.value === a)?.label ?? a;
const add = () => rows.value.push({ licence: "", action: "deny", note: "" });
const state = ref({ busy: false, error: "", saved: false });
const finish = (err?: unknown) => {
  state.value.busy = false;
  if (err) state.value.error = failure(err);
  else state.value.saved = true;
};
function save() {
  state.value = { busy: true, error: "", saved: false };
  emit(
    "save",
    {
      rules: rows.value.filter((r) => r.licence.trim()).map((r) => ({ licence: r.licence.trim(), action: r.action, ...(r.note.trim() ? { note: r.note.trim() } : {}) })),
      unlisted: unlisted.value,
      unknown: unknown.value,
      ignored: ignored.value.split(/\s+/).filter(Boolean),
      skip_development: skipDev.value,
    },
    finish,
  );
}
function remove() {
  if (!window.confirm("Remove this licence policy? Nothing it denies will be denied by it any more.")) return;
  state.value = { busy: true, error: "", saved: false };
  emit("remove", finish);
}
const summary = (l: LicencePolicyLayer) =>
  `${l.rules.length} ${l.rules.length === 1 ? "rule" : "rules"}; licences it doesn't list: ${label(l.unlisted).toLowerCase()}; not known: ${label(l.unknown).toLowerCase()}`;
</script>

<template>
  <div class="stack">
    <section v-if="level === 'org' && policy.enterprise" class="box" aria-labelledby="lp-e-h">
      <h2 id="lp-e-h" class="box-header h">The enterprise's policy</h2>
      <div class="pad stack-sm">
        <p class="small secondary">It applies to every repository here too, and the stricter of the two wins: this organization can't allow what it denies.</p>
        <p class="small">{{ summary(policy.enterprise) }}.</p>
        <ul v-if="policy.enterprise.rules.length" class="rules-ro small">
          <li v-for="r in policy.enterprise.rules" :key="r.licence">
            <span class="mono">{{ r.licence }}</span>: {{ label(r.action).toLowerCase() }}<span v-if="r.note" class="secondary"> ({{ r.note }})</span>
          </li>
        </ul>
      </div>
    </section>

    <section class="box" aria-labelledby="lp-h">
      <h2 id="lp-h" class="box-header h">{{ level === "org" ? "This organization's policy" : "The enterprise's policy" }}</h2>
      <div class="pad stack-sm">
        <p class="small secondary">
          What the licences of repositories' dependencies may be, as the code graph knows them from the packages Hagane has fetched. An expression with OR is
          allowed when any of its choices is; with AND, only when all are. A denied licence blocks merging a pull request that brings it in only where a
          ruleset's <span class="mono">licence_compliance</span> rule applies; one flagged for review never blocks.
        </p>
        <p v-if="policy.set && policy.policy" class="small secondary">
          Set<template v-if="policy.policy.updated_by"> by {{ policy.policy.updated_by }}</template> <RelTime :at="policy.policy.updated_at" />.
        </p>
        <p v-else class="small secondary">None yet: {{ level === "org" ? "only the enterprise's applies." : "every licence is allowed." }}</p>
      </div>
      <form v-if="canWrite" class="pad stack-sm" @submit.prevent="save">
        <table v-if="rows.length" class="rules">
          <thead>
            <tr>
              <th scope="col">Licence (SPDX)</th>
              <th scope="col">Action</th>
              <th scope="col">Note</th>
              <th scope="col"><span class="sr-only">Remove</span></th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="(r, i) in rows" :key="i">
              <td><input v-model="r.licence" class="input mono" :aria-label="`Licence ${i + 1}`" placeholder="GPL-3.0-only" spellcheck="false" autocomplete="off" /></td>
              <td>
                <select v-model="r.action" class="input" :aria-label="`Action for licence ${i + 1}`">
                  <option v-for="a in actions" :key="a.value" :value="a.value">{{ a.label }}</option>
                </select>
              </td>
              <td><input v-model="r.note" class="input" :aria-label="`Note for licence ${i + 1}`" maxlength="500" /></td>
              <td>
                <button type="button" class="btn btn-small" :aria-label="`Remove licence ${i + 1}`" @click="rows.splice(i, 1)"><Icon name="trash" /></button>
              </td>
            </tr>
          </tbody>
        </table>
        <div><button type="button" class="btn btn-small" @click="add"><Icon name="plus" />Add a licence</button></div>
        <div class="field">
          <label for="lp-unlisted">Licences no rule names</label>
          <select id="lp-unlisted" v-model="unlisted" class="input">
            <option v-for="a in actions" :key="a.value" :value="a.value">{{ a.label }}</option>
          </select>
          <p class="help small secondary">Deny, with rules allowing what may be used, to keep to an allowlist.</p>
        </div>
        <div class="field">
          <label for="lp-unknown">Dependencies whose licence isn't known</label>
          <select id="lp-unknown" v-model="unknown" class="input">
            <option v-for="a in actions" :key="a.value" :value="a.value">{{ a.label }}</option>
          </select>
          <p class="help small secondary">
            A licence is known only for versions Hagane has fetched for the dependency graphs, when the package declares one in SPDX terms.
          </p>
        </div>
        <div class="field">
          <label for="lp-ignored">Dependencies not checked</label>
          <textarea id="lp-ignored" v-model="ignored" class="input mono" rows="3" spellcheck="false" placeholder="npm:left-pad" />
          <p class="help small secondary">One per line, as ecosystem:name (go, cargo, npm, pypi, maven, nuget). Only this policy skips them.</p>
        </div>
        <label class="check"><input v-model="skipDev" type="checkbox" /> Don't check dependencies only for development or the build</label>
        <div class="form-actions">
          <button type="submit" class="btn btn-primary" :disabled="state.busy">Save</button>
          <button v-if="policy.set" type="button" class="btn btn-danger" :disabled="state.busy" @click="remove">Remove the policy</button>
          <span v-if="state.saved" class="small text-success" role="status">Saved.</span>
        </div>
        <p v-if="state.error" class="text-danger" role="alert">{{ state.error }}</p>
      </form>
      <div v-else-if="policy.set && policy.policy" class="pad stack-sm">
        <p class="small">{{ summary(policy.policy) }}.</p>
        <ul v-if="policy.policy.rules.length" class="rules-ro small">
          <li v-for="r in policy.policy.rules" :key="r.licence">
            <span class="mono">{{ r.licence }}</span>: {{ label(r.action).toLowerCase() }}<span v-if="r.note" class="secondary"> ({{ r.note }})</span>
          </li>
        </ul>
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

.rules {
  width: 100%;
  border-collapse: collapse;
}

.rules th {
  text-align: left;
  font-weight: 600;
  font-size: var(--font-size-small);
  padding-bottom: var(--space-1);
}

.rules td {
  padding: var(--space-1) var(--space-2) var(--space-1) 0;
}

.rules td .input {
  width: 100%;
}

.rules-ro {
  margin: 0;
  padding-left: var(--space-4);
}

.check {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}
</style>
