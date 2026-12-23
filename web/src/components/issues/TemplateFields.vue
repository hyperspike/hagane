<script setup lang="ts">
// An issue form's elements. answers has one entry for each, in order.
import MarkdownInput from "@/components/MarkdownInput.vue";
import SafeHtml from "@/components/SafeHtml.vue";
import type { Answer, Field } from "@/lib/issueForm";

defineProps<{ fields: Field[] }>();
const answers = defineModel<Answer[]>({ required: true });
const text = (i: number) => answers.value[i] as string;
const set = (i: number, a: Answer) => (answers.value = answers.value.map((x, n) => (n === i ? a : x)));
function toggle(i: number, label: string, on: boolean) {
  const now = (answers.value[i] as string[]).filter((x) => x !== label);
  set(i, on ? [...now, label] : now);
}
const checked = (e: Event) => (e.target as HTMLInputElement).checked;
const value = (e: Event) => (e.target as HTMLInputElement).value;
</script>

<template>
  <template v-for="(f, i) in fields" :key="i">
    <SafeHtml v-if="f.type === 'markdown'" :html="f.html ?? ''" />
    <fieldset v-else-if="f.type === 'checkboxes' || f.multiple" class="field" :aria-describedby="f.html ? `tf-${i}-d` : undefined">
      <legend class="label">{{ f.label }}<span v-if="f.required" class="muted"> (required)</span></legend>
      <SafeHtml v-if="f.html" :id="`tf-${i}-d`" class="help" :html="f.html" />
      <label v-for="o in f.options" :key="o.label" class="choice">
        <input type="checkbox" :checked="answers[i]?.includes(o.label)" :required="o.required" @change="toggle(i, o.label, checked($event))" />
        <span>{{ o.label }}<span v-if="o.required" class="help">Required</span></span>
      </label>
    </fieldset>
    <div v-else class="field">
      <label :for="`tf-${i}`">{{ f.label }}<span v-if="f.required" class="muted"> (required)</span></label>
      <SafeHtml v-if="f.html" :id="`tf-${i}-d`" class="help" :html="f.html" />
      <select v-if="f.type === 'dropdown'" :id="`tf-${i}`" class="input" :required="f.required" :value="text(i)" :aria-describedby="f.html ? `tf-${i}-d` : undefined" @change="set(i, value($event))">
        <option value="">{{ f.required ? "Choose one" : "None" }}</option>
        <option v-for="o in f.options" :key="o.label" :value="o.label">{{ o.label }}</option>
      </select>
      <input
        v-else-if="f.type === 'input'"
        :id="`tf-${i}`"
        class="input"
        :value="text(i)"
        :required="f.required"
        :placeholder="f.placeholder"
        :aria-describedby="f.html ? `tf-${i}-d` : undefined"
        autocomplete="off"
        @input="set(i, value($event))"
      />
      <textarea
        v-else-if="f.render"
        :id="`tf-${i}`"
        class="input mono"
        rows="6"
        :value="text(i)"
        :required="f.required"
        :placeholder="f.placeholder"
        :aria-describedby="f.html ? `tf-${i}-d` : undefined"
        spellcheck="false"
        @input="set(i, value($event))"
      />
      <MarkdownInput
        v-else
        :id="`tf-${i}`"
        :model-value="text(i)"
        rows="6"
        :required="f.required"
        :placeholder="f.placeholder"
        :aria-describedby="f.html ? `tf-${i}-d` : undefined"
        @update:model-value="set(i, $event)"
      />
    </div>
  </template>
</template>
