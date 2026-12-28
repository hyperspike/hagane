<script setup lang="ts">
// Enterprise settings › Passkeys (docs/design/passkey-admin-approval.md
// §4–5): whether admins must have a passkey, and the two-person rule; who
// of them has one; and resetting the passkeys of someone who lost theirs.
// Saving the policy asks for your passkey (and, with the two-person rule
// on, another owner's) through the passkey dialog.
import { ref, watch } from "vue";
import { api } from "@/api/client";
import type { components } from "@/api/schema";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import RelTime from "@/components/RelTime.vue";
import { useEnterprise } from "@/lib/enterprise";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";

const { slug, can } = useEnterprise();
const round = ref(0);
const policy = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/passkey-policy", { params: { path: { enterprise: slug.value } } })),
);
const people = useLoad(
  () => `${slug.value}#${round.value}`,
  () => call(api.GET("/enterprises/{enterprise}/passkey-enrolment", { params: { path: { enterprise: slug.value } } })),
);
const form = ref<components["schemas"]["UpdatePasskeyPolicy"]>({});
watch(
  () => policy.data,
  (p) => {
    if (p) form.value = { mode: p.mode, grace_days: p.grace_days, two_person: p.two_person };
  },
  { immediate: true },
);
const busy = ref(false);
const error = ref("");
const saved = ref("");
const resetting = ref("");

async function run(f: () => Promise<unknown>, ok: string) {
  busy.value = true;
  error.value = saved.value = "";
  try {
    await f();
    saved.value = ok;
    resetting.value = "";
    round.value++;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
const save = () =>
  run(
    () =>
      call(
        api.PATCH("/enterprises/{enterprise}/passkey-policy", {
          params: { path: { enterprise: slug.value } },
          body: { ...form.value, two_person: form.value.mode === "required" && !!form.value.two_person },
        }),
      ),
    "Saved.",
  );
const reset = (login: string) =>
  run(
    () => call(api.DELETE("/enterprises/{enterprise}/members/{login}/passkeys", { params: { path: { enterprise: slug.value, login } } })),
    `${login}'s passkeys were removed, and they were told by email.`,
  );
</script>

<template>
  <div class="stack">
    <h2 class="title">Passkeys</h2>
    <p class="secondary intro">
      A passkey is a second factor, kept in Hagane beside your identity provider's sign-in, that sensitive admin actions ask for: sign-in and
      single sign-on, the IP allowlist, token policy, roles, audit streams and retention, freezes and emergency overrides.
    </p>
    <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
    <p v-if="saved" class="flash" role="status">{{ saved }}</p>

    <section class="box" aria-labelledby="pp-h">
      <header class="box-header"><h3 id="pp-h" class="h">Policy</h3></header>
      <ErrorState v-if="policy.error" :error="policy.error" />
      <Loading v-else-if="!policy.data" />
      <form v-else class="box-row stack" @submit.prevent="save">
        <fieldset class="stack" :disabled="!can('enterprise.passkeys.write')">
          <legend class="sr-only">Who must have a passkey</legend>
          <label><input v-model="form.mode" type="radio" value="off" /> Off: admins with a passkey are asked for it; others aren't</label>
          <label><input v-model="form.mode" type="radio" value="required" /> Required of every enterprise owner and org owner</label>
          <label v-if="form.mode === 'required'">
            Grace for admins without one
            <input v-model.number="form.grace_days" class="input days" type="number" min="0" max="90" /> days
          </label>
          <label v-if="form.mode === 'required'">
            <input v-model="form.two_person" type="checkbox" /> Two-person rule: changes to sign-in, single sign-on, the audit trail, retention
            and deleting an organization also need another owner's approval with their passkey
          </label>
        </fieldset>
        <p v-if="policy.data.enrol_by" class="small secondary">Admins without a passkey must add one before <RelTime :at="policy.data.enrol_by" />.</p>
        <div v-if="can('enterprise.passkeys.write')">
          <button type="submit" class="btn btn-primary" :disabled="busy">Save</button>
        </div>
      </form>
    </section>

    <section class="box" aria-labelledby="pe-h">
      <header class="box-header"><h3 id="pe-h" class="h">Admins</h3></header>
      <ErrorState v-if="people.error" :error="people.error" />
      <Loading v-else-if="!people.data" />
      <p v-else-if="!people.data.items.length" class="box-row secondary">No admins.</p>
      <ul v-else class="list">
        <li v-for="p in people.data.items" :key="p.login" class="box-row row">
          <div class="grow">
            <p>
              <strong>{{ p.login }}</strong>
              <span class="small secondary">
                · <template v-if="p.enterprise_owner">Enterprise owner</template
                ><template v-if="p.enterprise_owner && p.org_owner">, </template
                ><template v-if="p.org_owner">owner of {{ p.org_owner }} org{{ p.org_owner === 1 ? "" : "s" }}</template>
              </span>
            </p>
            <p class="small" :class="p.passkeys ? 'secondary' : 'text-danger'">
              {{ p.passkeys ? `${p.passkeys} passkey${p.passkeys === 1 ? "" : "s"}` : "No passkey" }}
              <template v-if="p.last_used_at"> · last used <RelTime :at="p.last_used_at" /></template>
            </p>
          </div>
          <template v-if="can('enterprise.passkeys.write') && p.passkeys">
            <button v-if="resetting !== p.login" type="button" class="btn btn-small" :aria-label="`Reset ${p.login}'s passkeys`" @click="resetting = p.login">
              Reset
            </button>
            <span v-else class="field-row">
              <button type="button" class="btn btn-small btn-danger" :disabled="busy" @click="reset(p.login)">Remove all {{ p.passkeys }}</button>
              <button type="button" class="btn btn-small" @click="resetting = ''">Cancel</button>
            </span>
          </template>
        </li>
      </ul>
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.row {
  display: flex;
  gap: 12px;
  align-items: center;
}

.grow {
  flex: 1;
}

.grow p {
  margin: 0;
}

.list {
  margin: 0;
  padding: 0;
  list-style: none;
}

fieldset {
  margin: 0;
  padding: 0;
  border: 0;
}

.days {
  width: 5rem;
}
</style>
