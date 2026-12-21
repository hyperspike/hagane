<script setup lang="ts">
import { CVDS, THEMES, cvd, theme } from "@/lib/theme";

const cvdLabel: Record<(typeof CVDS)[number], string> = {
  none: "Default colours",
  "deuteranopia-protanopia": "Deuteranopia / protanopia",
  tritanopia: "Tritanopia",
};
</script>

<template>
  <footer class="app-footer">
    <div class="inner">
      <span>Hagane</span>
      <span class="spacer" />
      <label class="pick">
        <span class="sr-only">Theme</span>
        <select v-model="theme" class="select">
          <option v-for="t in THEMES" :key="t" :value="t">{{ t === "auto" ? "Auto theme" : t === "light" ? "Light" : "Dark" }}</option>
        </select>
      </label>
      <label class="pick">
        <span class="sr-only">Colour vision</span>
        <select v-model="cvd" class="select">
          <option v-for="c in CVDS" :key="c" :value="c">{{ cvdLabel[c] }}</option>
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
