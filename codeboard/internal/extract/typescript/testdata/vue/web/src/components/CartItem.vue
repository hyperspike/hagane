<template>
  <li :class="{ 'item-row': true, active: on }" @click="toggle"><slot name="label" text="item" /> {{ price }}</li>
</template>

<script>
import { format } from '../lib/money'

export default {
  props: ['cents'],
  data() {
    return { on: false, count: 0 }
  },
  computed: {
    price() {
      return format(this.cents)
    },
  },
  methods: {
    toggle() {
      this.on = !this.on
      this.bump(1)
    },
    bump: function (n) {
      this.count += n
    },
  },
  mounted() {
    this.toggle()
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
