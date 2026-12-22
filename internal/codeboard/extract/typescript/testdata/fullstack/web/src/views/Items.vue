<script setup lang="ts">
import { useRouter } from 'vue-router'
import { getItem } from '../api'

const router = useRouter()
function open(id: number) {
  getItem(id)
  router.push(`/items/${id}`)
}
</script>

<template>
  <RouterLink to="/">Home</RouterLink>
  <router-link :to="{ name: 'item', params: { id: 1 } }">First</router-link>
  <button @click="open(2)">Open</button>
</template>
