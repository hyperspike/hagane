<script setup lang="ts">
// An org's security: the vulnerabilities in its repos that you may see
// (docs/design/security-overview.md), and for its security readers the
// behaviour findings (docs/design/security-signals.md §7.2) in the org,
// and its members and agents, frozen or thawed here. The rules and
// settings are the enterprise's.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import SecurityFindings from "@/components/security/SecurityFindings.vue";
import SecurityPeople from "@/components/security/SecurityPeople.vue";
import SecurityRules from "@/components/security/SecurityRules.vue";
import SecurityVulnerabilities from "@/components/security/SecurityVulnerabilities.vue";
import { useOrg } from "@/lib/org";
import type { SecurityScope } from "@/lib/securityCalls";

const { login, can } = useOrg();
const route = useRoute();
const scope = computed<SecurityScope>(() => ({ kind: "org", login: login.value }));
const behaviour = computed(() => can("org.security.read"));
const tab = computed(() => (behaviour.value && route.query.tab === "behaviour" ? "behaviour" : "vulnerabilities"));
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
      <p class="secondary">
        The vulnerabilities in this organization's repositories<template v-if="behaviour">, what the detector found, who it was about, and the rules that read its signals</template>.
      </p>
    </header>
    <nav v-if="behaviour" class="tabs" aria-label="Security">
      <RouterLink :to="{ query: {} }" class="tab" :class="{ active: tab === 'vulnerabilities' }" :aria-current="tab === 'vulnerabilities' ? 'page' : undefined">Vulnerabilities</RouterLink>
      <RouterLink :to="{ query: { tab: 'behaviour' } }" class="tab" :class="{ active: tab === 'behaviour' }" :aria-current="tab === 'behaviour' ? 'page' : undefined">Behaviour</RouterLink>
    </nav>
    <SecurityVulnerabilities v-if="tab === 'vulnerabilities'" :scope="scope" />
    <template v-else>
      <SecurityFindings :scope="scope" :can-write="can('org.security.write')" @person="look" />
      <div ref="people">
        <SecurityPeople v-model:person="person" :scope="scope" :can-write="can('org.security.write')" />
      </div>
      <SecurityRules :scope="scope" :can-write="can('org.security.write')" />
    </template>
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
