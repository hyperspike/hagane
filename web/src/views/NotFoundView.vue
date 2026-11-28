<script setup lang="ts">
import { useTitle } from '@/lib/title'

useTitle(() => 'Not found')
</script>

<template>
  <h1>Not found</h1>
  <p>There is nothing at this address, or you cannot see it.</p>
  <p><RouterLink to="/">Back to your scopes</RouterLink></p>
</template>
