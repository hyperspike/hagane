<!-- The shop's root component. <Fake/> in a comment is not a use. -->
<script setup lang="ts">
import CartItem from './components/CartItem.vue'
import CartSummary from '@/components/CartSummary.vue'
import { format } from '@/lib/money'
import './styles/main.css'
import logo from './assets/logo.svg'

const total = format(1250)
</script>

<template>
  <div class="cart">
    <img :src="logo" />
    <img src="./assets/logo.svg" alt="" id="banner" />
    <CartItem v-for="i in 3" :key="i">
      <template #label="{ text }">
        <span>{{ text }}</span>
      </template>
    </CartItem>
    <template v-if="total">
      <cart-summary :total="total" />
    </template>
    <RouterView />
  </div>
</template>

<style scoped>
/* The cart grid. */
.cart { gap: 1rem; }
</style>
