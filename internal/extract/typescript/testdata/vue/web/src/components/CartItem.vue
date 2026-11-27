<template>
  <li :class="{ 'item-row': true, active: on }"><slot name="label" text="item" /> {{ price }}</li>
</template>

<script>
import { format } from '../lib/money'

export default {
  props: ['cents'],
  computed: {
    price() {
      return format(this.cents)
    },
  },
}
</script>

<style>
.item-row { display: flex; }
.active { font-weight: bold; }
</style>

<style lang="scss">
.nested { &:hover { color: red; } }
</style>
