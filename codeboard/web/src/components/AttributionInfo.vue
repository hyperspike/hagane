<script setup lang="ts">
// How a memory or revision was saved: a one-line summary, with the
// client-reported details behind a disclosure (as the portal's layout.html).
import type { Attribution } from '@/api/types'

defineProps<{ attribution: Attribution | null | undefined }>()
</script>

<template>
  <template v-if="attribution">
    {{ attribution.summary }}
    <details v-if="attribution.channel">
      <summary>Client metadata</summary>
      <dl class="prov">
        <dt>Entry point</dt><dd>{{ attribution.channel }}</dd>
        <template v-if="attribution.auth_method"><dt>Authentication</dt><dd>{{ attribution.auth_method }}</dd></template>
        <dt>MCP client name</dt><dd><template v-if="attribution.client_name">{{ attribution.client_name }}<template v-if="attribution.client_name_label"> ({{ attribution.client_name_label }})</template></template><template v-else>Not recorded</template></dd>
        <template v-if="attribution.client_version"><dt>Client version</dt><dd>{{ attribution.client_version }}</dd></template>
        <template v-if="attribution.application_name"><dt>OAuth application</dt><dd>{{ attribution.application_name }}</dd></template>
        <template v-if="attribution.tool"><dt>Tool</dt><dd>{{ attribution.tool }}</dd></template>
        <template v-if="attribution.protocol_version"><dt>MCP protocol</dt><dd>{{ attribution.protocol_version }}</dd></template>
        <template v-if="attribution.server_version"><dt>Server version</dt><dd>{{ attribution.server_version }}</dd></template>
        <template v-if="attribution.agent"><dt>Agent</dt><dd>{{ attribution.agent }}</dd></template>
      </dl>
    </details>
  </template>
</template>
