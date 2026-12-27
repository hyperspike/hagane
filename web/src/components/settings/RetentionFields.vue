<script setup lang="ts">
// Editing package retention rules (PackageRetention): a number of days for
// untagged versions, and tag rules one a line. The parent saves them.
import { computed, ref, watch } from "vue";
import { parseTagRules, tagRulesText, type TagRule } from "@/lib/packages";

type Retention = { untagged_days?: number; tags?: TagRule[] };
const props = defineProps<{ id: string; value: Retention }>();
const emit = defineEmits<{ change: [value: Retention, error: string] }>();
const days = ref("");
const text = ref("");
watch(
  () => props.value,
  (v) => {
    days.value = v.untagged_days ? String(v.untagged_days) : "";
    text.value = tagRulesText(v.tags);
  },
  { immediate: true },
);
const parsed = computed(() => parseTagRules(text.value));
const daysError = computed(() => {
  if (!days.value.trim()) return "";
  const n = Number(days.value);
  return Number.isInteger(n) && n >= 1 && n <= 3650 ? "" : "1 to 3650 days, or empty to keep them.";
});
watch([days, parsed], () => {
  const out: Retention = { tags: parsed.value.rules };
  if (days.value.trim() && !daysError.value) out.untagged_days = Number(days.value);
  emit("change", out, daysError.value || parsed.value.error);
});
</script>

<template>
  <div class="stack">
    <div class="field">
      <label :for="`${id}-days`" class="strong">Delete untagged versions after</label>
      <span class="row">
        <input :id="`${id}-days`" v-model="days" class="input days" inputmode="numeric" placeholder="never" :aria-describedby="`${id}-days-help`" :aria-invalid="!!daysError" />
        days
      </span>
      <span :id="`${id}-days-help`" class="help">
        A version without a tag that was pushed this long ago goes, with its platforms and what refers to it (signatures, SBOMs) unless they have tags of their own.
      </span>
      <span v-if="daysError" class="text-danger small" role="alert">{{ daysError }}</span>
    </div>
    <div class="field">
      <label :for="`${id}-tags`" class="strong">Delete tags</label>
      <textarea :id="`${id}-tags`" v-model="text" class="input mono" rows="3" placeholder="agent-* 7 3" :aria-describedby="`${id}-tags-help`" :aria-invalid="!!parsed.error" />
      <span :id="`${id}-tags-help`" class="help">
        One rule a line: a pattern, the days a matching tag is kept, and how many of an image's newest matching tags to keep anyway. <span class="mono">agent-* 7 3</span>
        deletes agents' tags after a week but the newest three. Immutable tags never go; the version a deleted tag named then counts as untagged.
      </span>
      <span v-if="parsed.error" class="text-danger small" role="alert">{{ parsed.error }}</span>
    </div>
  </div>
</template>

<style scoped>
.row {
  display: flex;
  align-items: center;
  gap: var(--space-2);
}

.days {
  width: 7rem;
}
</style>
