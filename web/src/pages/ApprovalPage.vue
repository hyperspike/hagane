<script setup lang="ts">
// One approval request, to decide or to see how it went.
import { computed, ref } from "vue";
import { useRoute } from "vue-router";
import { api } from "@/api/client";
import ApprovalCard from "@/components/approvals/ApprovalCard.vue";
import ErrorState from "@/components/ErrorState.vue";
import Icon from "@/components/Icon.vue";
import Loading from "@/components/Loading.vue";
import { param } from "@/lib/links";
import { call, useLoad } from "@/lib/load";

const route = useRoute();
const id = computed(() => param(route.params.id));
const round = ref(0);
const a = useLoad(() => `${id.value}#${round.value}`, () => call(api.GET("/approvals/{approval_id}", { params: { path: { approval_id: id.value } } })));
</script>

<template>
  <div class="container page narrow stack">
    <p><RouterLink :to="{ name: 'approvals' }" class="small"><Icon name="arrow-left" :size="12" /> Approvals</RouterLink></p>
    <ErrorState v-if="a.error" :error="a.error" />
    <Loading v-else-if="!a.data" />
    <ApprovalCard v-else :a="a.data" open @decided="(x) => (a.data = x)" />
  </div>
</template>

<style scoped>
.narrow {
  max-width: 880px;
}

.stack > p {
  margin: 0;
}
</style>
