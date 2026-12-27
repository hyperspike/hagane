<script setup lang="ts">
import { t } from "@/lib/i18n";
import { CVDS, CVD_LABELS, THEMES, cvd, theme } from "@/lib/theme";
</script>

<template>
  <footer class="app-footer">
    <div class="inner">
      <span>{{ t("app.name") }}</span>
      <span class="spacer" />
      <label class="pick">
        <span class="sr-only">{{ t("app.theme") }}</span>
        <select v-model="theme" class="select">
          <option v-for="th in THEMES" :key="th" :value="th">{{ t(`app.theme.${th}`) }}</option>
        </select>
      </label>
      <label class="pick">
        <span class="sr-only">{{ t("app.cvd") }}</span>
        <select v-model="cvd" class="select">
          <option v-for="c in CVDS" :key="c" :value="c">{{ CVD_LABELS[c] }}</option>
        </select>
      </label>
    </div>
  </footer>
</template>

<style scoped>
.app-footer {
  background: var(--color-surface-chrome);
  border-top: var(--border-width) solid var(--color-border-default);
}

.inner {
  display: flex;
  align-items: center;
  gap: var(--space-3);
  flex-wrap: wrap;
  padding: 8px 20px;
}

.select {
  height: 26px;
  padding: 0 6px;
  border: var(--border-width) solid var(--color-border-input);
  border-radius: var(--radius-default);
  background: var(--color-surface-input);
  font-size: var(--font-size-ui-sm);
}
</style>
