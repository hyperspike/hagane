<script setup lang="ts">
// "Sign in again to continue": shown when the API asks for a recent
// sign-in (lib/stepupState.ts). The button goes to the IdP and back here.
import { dismissStepUp, stepUp } from "@/lib/stepupState";
import { t } from "@/lib/i18n";
import Icon from "./Icon.vue";
</script>

<template>
  <div v-if="stepUp.url" class="step-up" role="alertdialog" aria-labelledby="step-up-title" aria-describedby="step-up-detail">
    <div class="inner">
      <Icon name="alert" :size="16" />
      <div class="text">
        <strong id="step-up-title">{{ t("step-up.title") }}</strong>
        <p id="step-up-detail" class="muted">{{ stepUp.detail ?? t("step-up.detail") }}</p>
      </div>
      <a :href="stepUp.url" class="btn btn-primary">{{ t("step-up.go") }}</a>
      <button type="button" class="btn" @click="dismissStepUp">{{ t("step-up.dismiss") }}</button>
    </div>
  </div>
</template>

<style scoped>
.step-up {
  background: var(--color-surface-chrome);
  border-bottom: var(--border-width) solid var(--color-attention-text);
}

.inner {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  padding: 8px 16px;
}

.text {
  flex: 1;
}

.text p {
  margin: 0;
}
</style>
