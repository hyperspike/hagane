<script setup lang="ts">
// Your settings › Appearance: the theme and colour vision, the footer's
// choices too. They apply at once and are kept in this browser.
import { CVDS, CVD_LABELS, THEMES, cvd, theme, type Theme } from "@/lib/theme";

const themes: Record<Theme, string> = {
  auto: "Same as your system",
  light: "Light",
  dark: "Dark",
  hyperspike: "Hyperspike purple, light or dark as your system is",
  "hyperspike-light": "Hyperspike purple, light",
  "hyperspike-dark": "Hyperspike purple, dark",
};
</script>

<template>
  <div class="stack">
    <h2 class="title">Appearance</h2>
    <p class="secondary intro">These apply at once, and only in this browser.</p>
    <section class="box" aria-labelledby="ua-theme">
      <h3 id="ua-theme" class="box-header h">Theme</h3>
      <div class="pad stack-sm" role="radiogroup" aria-labelledby="ua-theme">
        <label v-for="t in THEMES" :key="t" class="choice"><input v-model="theme" type="radio" name="ua-theme" :value="t" />{{ themes[t] }}</label>
      </div>
    </section>
    <section class="box" aria-labelledby="ua-cvd">
      <h3 id="ua-cvd" class="box-header h">Colour vision</h3>
      <div class="pad stack-sm" role="radiogroup" aria-labelledby="ua-cvd">
        <label v-for="c in CVDS" :key="c" class="choice"><input v-model="cvd" type="radio" name="ua-cvd" :value="c" />{{ CVD_LABELS[c] }}</label>
      </div>
    </section>
  </div>
</template>

<style scoped>
.title {
  margin: 0;
  font-size: var(--font-size-h3);
  font-weight: normal;
}

.intro {
  margin: 0;
}

.h {
  margin: 0;
  font-size: var(--font-size-base);
}

.pad {
  padding: var(--space-4);
}

.stack-sm {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.choice {
  display: flex;
  align-items: baseline;
  gap: var(--space-2);
  font-weight: normal;
}
</style>
