<script setup lang="ts">
// Org settings › Audit log: everything done in the org, and by whom.
import { computed } from "vue";
import AuditLog from "@/components/audit/AuditLog.vue";
import { orgAudit } from "@/lib/auditScope";
import { useOrg } from "@/lib/org";

const { login } = useOrg();
const scope = computed(() => orgAudit(login.value));
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Audit log</h2>
      <p class="secondary small intro">Every change in {{ login }}, and who made it: people, bots, and agents with the human they acted for.</p>
    </div>
    <AuditLog :key="login" :scope="scope" />
  </div>
</template>

<style scoped>
.h {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: var(--space-1) 0 0;
}
</style>
