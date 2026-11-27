<template>
  <li><slot name="label" text="item" /> {{ price }}</li>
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
