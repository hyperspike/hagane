<script setup lang="ts">
// Your enterprise's security (docs/design/security-signals.md §7.2): what
// the detector found, the people and agents behind it, the rules, and the
// signal settings.
import { computed, ref } from "vue";
import SecurityFindings from "@/components/security/SecurityFindings.vue";
import SecurityPeople from "@/components/security/SecurityPeople.vue";
import SecurityRules from "@/components/security/SecurityRules.vue";
import SecuritySettings from "@/components/security/SecuritySettings.vue";
import { useEnterprise } from "@/lib/enterprise";
import type { SecurityScope } from "@/lib/securityCalls";

const { slug, can } = useEnterprise();
const scope = computed<SecurityScope>(() => ({ kind: "enterprise", slug: slug.value }));
const person = ref("");
const people = ref<HTMLElement | null>(null);
function look(login: string) {
  person.value = login;
  people.value?.scrollIntoView({ behavior: "smooth", block: "start" });
}
</script>

<template>
  <div class="stack">
    <header>
      <h2 class="h2">Security</h2>
      <p class="secondary">What the detector found in your enterprise, who it was about, and what it looks for.</p>
    </header>
    <SecurityFindings :scope="scope" :can-write="can('enterprise.security.write')" @person="look" />
    <div ref="people">
      <SecurityPeople v-model:person="person" :scope="scope" :can-write="can('enterprise.security.write')" />
    </div>
    <SecurityRules :scope="scope" :can-write="can('enterprise.security.write')" />
    <SecuritySettings v-if="can('enterprise.audit.read')" :slug="slug" :can-write="can('enterprise.audit.write')" />
  </div>
</template>

<style scoped>
.h2 {
  margin: 0;
  font-size: var(--font-size-h3);
}

header p {
  margin: var(--space-1) 0 0;
}
</style>
