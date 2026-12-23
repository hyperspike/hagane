<script setup lang="ts">
// A name: someone's here, or that of an account at the forge an issue was
// imported from, which links there and says so.
import { computed } from "vue";
import type { PrincipalRef } from "@/api/types";
import { foreign, from, nameOf } from "@/lib/byline";

const props = defineProps<{ who: PrincipalRef | undefined }>();
const url = computed(() => (foreign(props.who) ? props.who?.imported?.url : ""));
</script>

<template>
  <span class="byline"
    ><strong
      ><a v-if="url" :href="url" rel="noopener noreferrer nofollow" class="link-plain">{{ nameOf(who) }}</a
      ><template v-else>{{ nameOf(who) }}</template></strong
    ><span v-if="who?.imported" class="tag tag-outline" :title="foreign(who) ? `Imported from ${from(who)}, and no user here` : `Imported: ${who.imported.login} on ${from(who)}`">{{
      from(who)
    }}</span></span
  >
</template>

<style scoped>
.byline {
  display: inline-flex;
  align-items: center;
  flex-wrap: wrap;
  gap: var(--space-1);
}
</style>
