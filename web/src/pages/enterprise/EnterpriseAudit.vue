<script setup lang="ts">
// Enterprise settings › Audit log: every org's records, and the
// enterprise's own.
import { computed } from "vue";
import AuditLog from "@/components/audit/AuditLog.vue";
import { enterpriseAudit } from "@/lib/auditScope";
import { useEnterprise } from "@/lib/enterprise";

const { slug } = useEnterprise();
const scope = computed(() => enterpriseAudit(slug.value));
</script>

<template>
  <div class="stack">
    <div>
      <h2 class="h">Audit log</h2>
      <p class="secondary small intro">Every change across the enterprise and its organizations, and who made it. Filter by org with the Organization field.</p>
    </div>
    <AuditLog :key="slug" :scope="scope" with-org />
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
