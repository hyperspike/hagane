<script setup lang="ts">
// Org settings › Agent budgets: what the org's agent tasks may spend in a
// month (UTC) and how many may be active at once, and what each agent's
// tasks spent, month by month. For the org's owners. Each agent's own
// limits are on its page (Agents).
import { computed, reactive, ref, watch } from "vue";
import { api } from "@/api/client";
import ErrorState from "@/components/ErrorState.vue";
import Loading from "@/components/Loading.vue";
import { dollars, dollarsInput, parseDollars } from "@/lib/agenttasks";
import { orgAgentLink } from "@/lib/links";
import { call, useLoad } from "@/lib/load";
import { failure } from "@/lib/mutate";
import { useOrg } from "@/lib/org";

const { login: org, can } = useOrg();
const budgets = useLoad(org, () => call(api.GET("/orgs/{org}/agent-budgets", { params: { path: { org: org.value } } })));
const form = reactive({ monthly: "", running: 20 });
watch(() => budgets.data, (b) => b && Object.assign(form, { monthly: dollarsInput(b.monthly_cost), running: b.max_running }), { immediate: true });
const busy = ref(false);
const error = ref("");
const saved = ref(false);
async function save() {
  const monthly = parseDollars(form.monthly);
  if (Number.isNaN(monthly)) return void (error.value = "The monthly cost is in dollars, like 250 or 12.50; empty is no limit.");
  if (!Number.isInteger(form.running) || form.running < 1 || form.running > 10000) return void (error.value = "Tasks at once is 1 to 10,000.");
  busy.value = true;
  error.value = "";
  saved.value = false;
  try {
    budgets.data = await call(api.PUT("/orgs/{org}/agent-budgets", { params: { path: { org: org.value } }, body: { monthly_cost: monthly, max_running: form.running } }));
    saved.value = true;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}

/** This month and the eleven before it, as YYYY-MM, newest first. */
const months = computed(() => {
  const now = new Date();
  return Array.from({ length: 12 }, (_, i) => {
    const d = new Date(Date.UTC(now.getUTCFullYear(), now.getUTCMonth() - i, 1));
    return d.toISOString().slice(0, 7);
  });
});
const month = ref<string>(months.value[0] ?? "");
const usage = useLoad(
  () => `${org.value}#agent-usage-${month.value}`,
  () => call(api.GET("/orgs/{org}/agent-usage", { params: { path: { org: org.value }, query: { month: month.value } } })),
);
const share = (cost: number) => (usage.data?.cost ? Math.round((cost / usage.data.cost) * 100) : 0);
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Agent budgets</h2>
      <p class="secondary small intro">
        A task that would start over the month's budget, or past the tasks allowed at once, waits (held) and starts by itself when it may. A task whose usage takes the
        org over the month's budget is ended, and its token revoked. Months are calendar months in UTC; costs are as the agents report them.
      </p>
    </div>
    <ErrorState v-if="budgets.error" :error="budgets.error" />
    <Loading v-else-if="!budgets.data" />
    <template v-else>
      <form class="box" aria-label="The org's budgets" @submit.prevent="save">
        <fieldset class="pad plain stack-sm" :disabled="busy || !can('org.agentbudgets.write')">
          <p class="small">Spent this month: <strong class="mono">{{ dollars(budgets.data.spent) }}</strong><template v-if="budgets.data.monthly_cost"> of {{ dollars(budgets.data.monthly_cost) }}</template></p>
          <div class="field-row">
            <div class="field">
              <label for="ab-monthly">Monthly budget, in dollars</label>
              <input id="ab-monthly" v-model="form.monthly" class="input mono" inputmode="decimal" autocomplete="off" placeholder="No limit" />
            </div>
            <div class="field">
              <label for="ab-running">Tasks active at once</label>
              <input id="ab-running" v-model.number="form.running" class="input mono" type="number" min="1" max="10000" />
            </div>
          </div>
          <div v-if="can('org.agentbudgets.write')" class="field-row">
            <button type="submit" class="btn btn-primary">Save</button>
            <span v-if="saved" class="small text-success" role="status">Saved.</span>
          </div>
          <p v-if="error" class="text-danger" role="alert">{{ error }}</p>
        </fieldset>
      </form>

      <section class="box" aria-labelledby="au-h">
        <header class="box-header bar">
          <h3 id="au-h" class="h4">Usage by agent</h3>
          <label for="au-month" class="sr-only">Month</label>
          <select id="au-month" v-model="month" class="input input-small">
            <option v-for="m in months" :key="m" :value="m">{{ m }}</option>
          </select>
        </header>
        <ErrorState v-if="usage.error" :error="usage.error" />
        <Loading v-else-if="!usage.data" />
        <p v-else-if="!usage.data.items.length" class="box-empty">No agent tasks this month.</p>
        <table v-else class="table">
          <thead>
            <tr><th scope="col">Agent</th><th scope="col" class="num">Tasks made</th><th scope="col" class="num">Cost</th><th scope="col" class="num">Share</th></tr>
          </thead>
          <tbody>
            <tr v-for="u in usage.data.items" :key="u.agent">
              <td><RouterLink :to="orgAgentLink(org, u.agent)" class="mono">{{ u.agent }}</RouterLink></td>
              <td class="num">{{ u.tasks.toLocaleString() }}</td>
              <td class="num mono">{{ dollars(u.cost) }}</td>
              <td class="num">{{ share(u.cost) }}%</td>
            </tr>
          </tbody>
          <tfoot>
            <tr><th scope="row">All</th><td /><td class="num mono strong">{{ dollars(usage.data.cost) }}</td><td /></tr>
          </tfoot>
        </table>
      </section>
    </template>
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.h4 {
  margin: 0;
  font-size: var(--font-size-base);
}

.intro {
  margin: var(--space-1) 0 0;
  max-width: 70ch;
}

.bar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-3);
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

.stack-sm p {
  margin: 0;
}

.table {
  width: 100%;
  border-collapse: collapse;
}

.table th,
.table td {
  padding: var(--space-2) var(--space-4);
  border-top: var(--border-width) solid var(--color-border-subtle);
  text-align: left;
}

.table .num {
  text-align: right;
}

.input-small {
  height: var(--control-height-small);
  padding: 0 8px;
}
</style>
