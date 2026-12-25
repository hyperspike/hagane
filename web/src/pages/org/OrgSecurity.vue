<script setup lang="ts">
// An org's security (docs/design/security-signals.md §7.2): findings in
// the org, and its members and agents, frozen or thawed here. The rules
// and settings are the enterprise's.
import { computed, ref } from "vue";
import SecurityFindings from "@/components/security/SecurityFindings.vue";
import SecurityPeople from "@/components/security/SecurityPeople.vue";
import SecurityRules from "@/components/security/SecurityRules.vue";
import { useOrg } from "@/lib/org";
import type { SecurityScope } from "@/lib/securityCalls";

const { login, can } = useOrg();
const scope = computed<SecurityScope>(() => ({ kind: "org", login: login.value }));
const person = ref("");
const people = ref<HTMLElement | null>(null);
function look(l: string) {
  person.value = l;
  people.value?.scrollIntoView({ behavior: "smooth", block: "start" });
}
</script>

<template>
  <div class="stack">
    <header>
      <h2 class="h2">Security</h2>
      <p class="secondary">What the detector found in this organization, who it was about, and the rules that read its signals.</p>
    </header>
    <SecurityFindings :scope="scope" :can-write="can('org.security.write')" @person="look" />
    <div ref="people">
      <SecurityPeople v-model:person="person" :scope="scope" :can-write="can('org.security.write')" />
    </div>
    <SecurityRules :scope="scope" :can-write="can('org.security.write')" />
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
