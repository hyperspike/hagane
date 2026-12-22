<script setup lang="ts">
import styles, { badge } from './Badge.module.css'
import Summary from '~widgets/CartSummary.vue'
import { useCssModule } from 'vue'

const own = useCssModule()
const classes = [styles.badge, styles['badge-red'], own.pill]
</script>

<template>
  <span :class="[$style.pill, theme.dark]"><img src="/favicon.svg" /><Summary /></span>
</template>

<style module>
.pill { border-radius: 9px; }
</style>

<style module="theme">
.dark { color: black; }
</style>
