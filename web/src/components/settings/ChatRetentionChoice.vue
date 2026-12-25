<script setup lang="ts">
// One chat retention setting: keep for ever (null), or delete after 1 to
// 3650 days. Used by the org's and the enterprise's chat retention.
import { computed, ref, watch } from "vue";

const props = defineProps<{ id: string; label: string; help: string }>();
const model = defineModel<number | null>({ required: true });
const days = ref(model.value ?? 365);
watch(model, (v) => {
  if (v != null) days.value = v;
});
const forever = computed({
  get: () => model.value == null,
  set: (f: boolean) => (model.value = f ? null : days.value),
});
function setDays() {
  if (model.value != null) model.value = days.value;
}
</script>

<template>
  <fieldset class="plain stack-xs">
    <legend class="lg">{{ props.label }}</legend>
    <label class="choice"><input v-model="forever" type="radio" :name="props.id" :value="true" /> Keep for ever</label>
    <label class="choice">
      <input v-model="forever" type="radio" :name="props.id" :value="false" />
      <span>Delete after</span>
      <input
        :id="`${props.id}-days`"
        v-model.number="days"
        type="number"
        min="1"
        max="3650"
        class="input days"
        :aria-label="`${props.label}: days`"
        :disabled="forever"
        required
        @input="setDays"
      />
      <span>days</span>
    </label>
    <p class="help small secondary">{{ props.help }}</p>
  </fieldset>
</template>

<style scoped>
.plain {
  margin: 0;
  border: 0;
  padding: 0;
  min-width: 0;
}

.lg {
  padding: 0;
  font-weight: 600;
}

.stack-xs {
  display: flex;
  flex-direction: column;
  gap: var(--space-2);
}

.choice {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  font-weight: normal;
}

.days {
  width: 7em;
}

.help {
  margin: 0;
}
</style>
