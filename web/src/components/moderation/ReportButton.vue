<script setup lang="ts">
// Report: a button that opens a small form under it, a category and what's
// wrong, and says who it goes to before you send it
// (docs/design/impersonation-and-abuse.md). Ten an hour, fifty a day.
import { computed, nextTick, reactive, ref, useId } from "vue";
import { api } from "@/api/client";
import Icon from "@/components/Icon.vue";
import { call } from "@/lib/load";
import { CATEGORIES, ROUTE_WORDS, reportsChanged, routeOf, type AbuseCategory, type AbuseTarget } from "@/lib/moderation";
import { failure } from "@/lib/mutate";
import { session } from "@/lib/session";

const props = withDefaults(defineProps<{ target: AbuseTarget; noun?: string; small?: boolean; align?: "left" | "right" }>(), { noun: "this", small: true, align: "right" });
const id = useId();
const open = ref(false);
const sent = ref(false);
const form = reactive({ category: "" as AbuseCategory | "", details: "", busy: false, error: "" });
const hint = computed(() => CATEGORIES.find((c) => c.value === form.category)?.hint ?? "");
const goesTo = computed(() => (form.category ? ROUTE_WORDS[routeOf(props.target.kind, form.category)] : ""));
const ready = computed(() => !!form.category && (form.category !== "other" || !!form.details.trim()));
const first = ref<HTMLSelectElement>();
async function toggle() {
  open.value = !open.value;
  sent.value = false;
  if (open.value) {
    await nextTick();
    first.value?.focus();
  }
}
async function send() {
  if (!form.category) return;
  form.busy = true;
  form.error = "";
  try {
    await call(api.POST("/abuse-reports", { body: { target: props.target, category: form.category, ...(form.details.trim() ? { details: form.details.trim() } : {}) } }));
    sent.value = true;
    form.category = "";
    form.details = "";
    reportsChanged.value++;
  } catch (e) {
    form.error = failure(e);
  } finally {
    form.busy = false;
  }
}
const mine = computed(() => session.user?.kind === "user");
</script>

<template>
  <span v-if="mine" class="report">
    <button type="button" class="btn" :class="{ 'btn-small': small }" :aria-expanded="open" :aria-controls="`${id}-f`" @click="toggle">
      <Icon name="alert" />Report
    </button>
    <div v-if="open" :id="`${id}-f`" class="box pop" :class="align" role="group" :aria-label="`Report ${noun}`">
      <p v-if="sent" class="box-body small" role="status">
        <Icon name="check" class="text-success" /> Thanks: it's reported. See what becomes of it in
        <RouterLink :to="{ name: 'user-reports' }">your reports</RouterLink>.
      </p>
      <form v-else class="box-body stack-s" @submit.prevent="send">
        <div class="field">
          <label :for="`${id}-cat`" class="label">What's wrong with {{ noun }}?</label>
          <select :id="`${id}-cat`" ref="first" v-model="form.category" class="input input-small" required>
            <option value="" disabled>Choose…</option>
            <option v-for="c in CATEGORIES" :key="c.value" :value="c.value">{{ c.label }}</option>
          </select>
          <p v-if="hint" class="help">{{ hint }}</p>
        </div>
        <div class="field">
          <label :for="`${id}-det`" class="label">Details<span v-if="form.category !== 'other'" class="muted"> (optional)</span></label>
          <textarea :id="`${id}-det`" v-model="form.details" class="input" rows="3" maxlength="2000" :required="form.category === 'other'" />
        </div>
        <p v-if="goesTo" class="small secondary">It goes to {{ goesTo }}. They see that you reported it.</p>
        <p v-if="form.error" class="small text-danger" role="alert">{{ form.error }}</p>
        <div class="field-row">
          <button type="submit" class="btn btn-small btn-primary" :disabled="form.busy || !ready">Send the report</button>
          <button type="button" class="btn btn-small" @click="open = false">Cancel</button>
        </div>
      </form>
    </div>
  </span>
</template>

<style scoped>
.report {
  position: relative;
  display: inline-flex;
}

.pop {
  position: absolute;
  top: calc(100% + 4px);
  right: 0;
  z-index: 5;
  width: min(22rem, 90vw);
  text-align: left;
  font-weight: normal;
  box-shadow: var(--shadow-popover);
}

.pop.left {
  right: auto;
  left: 0;
}

.pop p {
  margin: 0;
}

.stack-s {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}
</style>
