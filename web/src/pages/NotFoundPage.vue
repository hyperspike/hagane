<script setup lang="ts">
import ErrorState from "@/components/ErrorState.vue";
import { ApiError } from "@/lib/load";

const error = new ApiError(404, undefined);
</script>

<template>
  <div class="container page"><ErrorState :error="error" /></div>
</template>
