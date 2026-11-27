<script setup lang="ts">
import { ref } from 'vue'
import { format } from '@/lib/money'

const count = ref(0)
function add(n: number) {
  count.value += n
}
function reset() {
  count.value = 0
}
const items = [1, 2]
</script>

<template>
  <div>
    <button @click="add(1)" v-on:dblclick.prevent="reset">+</button>
    <p v-if="count > 0" :title="format(count)">{{ format(count) }}</p>
    <ul>
      <li v-for="(item, i) in items" :key="i">{{ item }} {{ missing() }}</li>
    </ul>
    <input v-model="count" @keyup.enter="() => add(2)" />
    <slot name="x" #default="{ text }">{{ text }}</slot>
  </div>
</template>
