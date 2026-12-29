<script setup lang="ts">
// Your enterprise's security: the vulnerabilities in every repo
// (docs/design/security-overview.md), and what the detector found
// (docs/design/security-signals.md §7.2), the people and agents behind
// it, the rules, the signal settings, and who receives the enterprise's
// Shared Signals. Each tab is for those who hold
// its permission.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import SecurityFindings from "@/components/security/SecurityFindings.vue";
import SecurityPeople from "@/components/security/SecurityPeople.vue";
import SecurityRules from "@/components/security/SecurityRules.vue";
import SecuritySettings from "@/components/security/SecuritySettings.vue";
import SecurityVulnerabilities from "@/components/security/SecurityVulnerabilities.vue";
import SharedSignalsStreams from "@/components/security/SharedSignalsStreams.vue";
import { useEnterprise } from "@/lib/enterprise";
import type { SecurityScope } from "@/lib/securityCalls";

const { slug, can } = useEnterprise();
const route = useRoute();
const scope = computed<SecurityScope>(() => ({ kind: "enterprise", slug: slug.value }));
const vulns = computed(() => can("enterprise.vulnerabilities.read"));
const behaviour = computed(() => can("enterprise.security.read"));
const tab = computed(() => {
  if (!vulns.value) return "behaviour";
  if (!behaviour.value) return "vulnerabilities";
  return route.query.tab === "behaviour" ? "behaviour" : "vulnerabilities";
});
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
      <p class="secondary">The vulnerabilities in your enterprise's repositories, what the detector found, who it was about, and what it looks for.</p>
    </header>
    <nav v-if="vulns && behaviour" class="tabs" aria-label="Security">
      <RouterLink :to="{ query: {} }" class="tab" :class="{ active: tab === 'vulnerabilities' }" :aria-current="tab === 'vulnerabilities' ? 'page' : undefined">Vulnerabilities</RouterLink>
      <RouterLink :to="{ query: { tab: 'behaviour' } }" class="tab" :class="{ active: tab === 'behaviour' }" :aria-current="tab === 'behaviour' ? 'page' : undefined">Behaviour</RouterLink>
    </nav>
    <SecurityVulnerabilities v-if="tab === 'vulnerabilities'" :scope="scope" />
    <template v-else>
      <SecurityFindings :scope="scope" :can-write="can('enterprise.security.write')" @person="look" />
      <div ref="people">
        <SecurityPeople v-model:person="person" :scope="scope" :can-write="can('enterprise.security.write')" />
      </div>
      <SecurityRules :scope="scope" :can-write="can('enterprise.security.write')" />
      <SecuritySettings v-if="can('enterprise.audit.read')" :slug="slug" :can-write="can('enterprise.audit.write')" />
      <SharedSignalsStreams v-if="can('enterprise.ssf.read')" :enterprise="slug" :write="can('enterprise.ssf.write')" />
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
