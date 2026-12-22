<template><p :title="label" @click="save(id)">{{ full }}</p></template>

<script lang="ts">
import { defineComponent } from 'vue'
import { mapGetters } from 'vuex'

export default defineComponent({
  inject: ['store'],
  props: { id: Number, label: { type: String, default: '' } },
  data: () => ({ draft: '' }),
  computed: {
    ...mapGetters(['user']),
    full: {
      get() {
        return this.label + this.draft
      },
      set(v: string) {
        this.draft = v
      },
    },
  },
  methods: { save: (id: number) => id },
})
</script>
