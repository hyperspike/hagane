<script setup lang="ts">
import { createClient } from "@connectrpc/connect";
import { CartService } from "../gen/shop/v1/cart_pb";

const client = createClient(CartService, transport);
async function refresh() {
  await client.list({});
}
</script>

<template><button @click="refresh">Refresh</button></template>
