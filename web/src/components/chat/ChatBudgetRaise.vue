<script setup lang="ts">
// A budget notice's offer (CH5): who may raise the budget a task hit
// raises it here, with the same call as its settings page: the org's
// monthly budget, or the agent's.
import { ref } from "vue";
import { api } from "@/api/client";
import { dollars, parseDollars } from "@/lib/agenttasks";
import { call } from "@/lib/load";
import { failure } from "@/lib/mutate";
import type { ChatMessage } from "@/lib/chat";

const props = defineProps<{ budget: NonNullable<ChatMessage["budget"]> }>();
const open = ref(false);
const amount = ref("");
const busy = ref(false);
const error = ref("");
const done = ref("");

async function raise() {
  const monthly = parseDollars(amount.value);
  // More than it was, or 0: no monthly budget at all.
  if (Number.isNaN(monthly) || (monthly !== 0 && monthly <= props.budget.limit)) {
    error.value = `Give more than ${dollars(props.budget.limit)}, or 0 for no monthly budget.`;
    return;
  }
  busy.value = true;
  error.value = "";
  try {
    const org = props.budget.org;
    if (props.budget.scope === "org") {
      const now = await call(api.GET("/orgs/{org}/agent-budgets", { params: { path: { org } } }));
      await call(api.PUT("/orgs/{org}/agent-budgets", { params: { path: { org } }, body: { monthly_cost: monthly, max_running: now.max_running } }));
    } else {
      await call(api.PATCH("/orgs/{org}/agents/{login}", { params: { path: { org, login: props.budget.agent } }, body: { task_budget: { monthly_cost: monthly } } }));
    }
    done.value = monthly === 0 ? "No monthly budget now." : `Raised to ${dollars(monthly)}.`;
    open.value = false;
  } catch (e) {
    error.value = failure(e);
  } finally {
    busy.value = false;
  }
}
</script>

<template>
  <span v-if="budget.can_raise && budget.scope !== 'task'" class="small">
    <span v-if="done">{{ done }}</span>
    <button v-else-if="!open" type="button" class="link-button" @click="open = true">Raise {{ budget.scope === "org" ? `${budget.org}'s` : `${budget.agent}'s` }} monthly budget</button>
    <form v-else class="row-actions" @submit.prevent="raise">
      <label :for="`raise-${budget.scope}-${budget.org}`" class="sr-only">New monthly budget in dollars</label>
      <input :id="`raise-${budget.scope}-${budget.org}`" v-model="amount" class="input input-small" inputmode="decimal" placeholder="$ a month" />
      <button type="submit" class="btn btn-small btn-primary" :disabled="busy">Raise</button>
      <button type="button" class="btn btn-small" @click="open = false">Cancel</button>
    </form>
    <span v-if="error" class="text-danger" role="alert">{{ error }}</span>
  </span>
</template>
