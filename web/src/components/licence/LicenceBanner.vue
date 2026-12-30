<script setup lang="ts">
// Across every page, for those who may see the licence (an enterprise's
// owners): the trial counting down, an expiry coming, the grace period,
// or the cell read-only for its licence. A valid licence shows nothing,
// and neither does a cell that doesn't enforce licences (the default).
import { ref, watchEffect } from "vue";
import Icon from "@/components/Icon.vue";
import { needsAttention, type Licence } from "@/lib/licence";
import { loadLicence } from "@/lib/licenceLoad";
import { session } from "@/lib/session";

const licence = ref<Licence | null>(null);
watchEffect(async () => {
  const u = session.user;
  licence.value = u?.enterprise && u.enterprise_permissions.includes("enterprise.licence.read") ? await loadLicence(u.enterprise) : null;
});
</script>

<template>
  <div v-if="licence && needsAttention(licence)" class="container licence-banner" role="status">
    <div class="banner" :class="{ urgent: licence.read_only || licence.state === 'grace' }">
      <Icon name="key" :class="licence.read_only || licence.state === 'grace' ? 'text-danger' : 'text-attention'" />
      <p class="grow">
        <template v-if="licence.tampered">The installed licence doesn't verify, so it counts as none. </template>
        {{ licence.reason }}
        <RouterLink :to="{ name: 'enterprise-licence', params: { enterprise: session.user!.enterprise } }">The licence</RouterLink>
      </p>
    </div>
  </div>
</template>

<style scoped>
.licence-banner {
  margin-top: var(--space-3);
}

.banner {
  display: flex;
  gap: var(--space-2);
  align-items: flex-start;
  padding: var(--space-2) var(--space-3);
  border: 1px solid var(--color-attention-text);
  border-radius: var(--radius-default);
}

.banner.urgent {
  border-color: var(--color-danger-text);
}

.grow {
  flex: 1;
  min-width: 0;
  margin: 0;
}
</style>
