<script setup lang="ts">
import AppFooter from "@/components/AppFooter.vue";
import AppHeader from "@/components/AppHeader.vue";
import LicenceBanner from "@/components/licence/LicenceBanner.vue";
import MaintenanceBanner from "@/components/MaintenanceBanner.vue";
import ImpersonationBanner from "@/components/moderation/ImpersonationBanner.vue";
import PasskeyDialog from "@/components/PasskeyDialog.vue";
import StepUpDialog from "@/components/StepUpDialog.vue";
import { t } from "@/lib/i18n";
</script>

<template>
  <a class="sr-only skip" href="#main">{{ t("app.skip") }}</a>
  <ImpersonationBanner />
  <AppHeader />
  <LicenceBanner />
  <MaintenanceBanner />
  <StepUpDialog />
  <main id="main" class="main">
    <RouterView />
  </main>
  <AppFooter />
  <PasskeyDialog />
</template>

<style scoped>
.main {
  flex: 1;
  display: flex;
  flex-direction: column;
}

.skip:focus {
  position: fixed;
  top: 8px;
  left: 8px;
  z-index: 10;
  width: auto;
  height: auto;
  padding: 8px 12px;
  clip: auto;
  background: var(--color-surface-page);
}
</style>
