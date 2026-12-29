<script setup lang="ts">
// An authenticator app being set up (docs/design/local-accounts.md §2):
// its QR code to scan, or its secret to type, and where its first code
// goes, which is the parent's.
import CopyLine from "@/components/CopyLine.vue";
import QrCode from "@/components/QrCode.vue";
import { groupSecret } from "@/lib/localaccounts";

defineProps<{ secret: string; uri: string; qr: string[] }>();
</script>

<template>
  <div class="totp">
    <QrCode :rows="qr" label="QR code for your authenticator app" />
    <div class="stack">
      <p class="small">
        Scan this with an authenticator app (such as your password manager's, or one on your phone), or type its key into it. Then enter the
        6-digit code it shows.
      </p>
      <CopyLine label="Key" :text="groupSecret(secret)" />
      <p class="small secondary">
        Or open <a :href="uri">the link</a> on a device whose authenticator app takes it.
      </p>
    </div>
  </div>
</template>

<style scoped>
.totp {
  display: flex;
  flex-wrap: wrap;
  gap: var(--space-3);
  align-items: flex-start;
}

.totp .stack {
  flex: 1;
  min-width: 14rem;
}

p {
  margin: 0;
}
</style>
