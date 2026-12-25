<script setup lang="ts">
// Where credentials were used from, a point per city, sized by how many
// hours it was seen in. Only with the enterprise's geo at city: the page
// shows no map when no sighting has a location. Points marked are places
// only one credential was used from.
import { computed } from "vue";
import { mapPoint, type City } from "@/lib/security";
import { LAND } from "@/lib/worldLand";

const props = defineProps<{ cities: City[]; marked?: Set<string> }>();
const most = computed(() => Math.max(1, ...props.cities.map((c) => c.seen)));
const points = computed(() =>
  props.cities
    .map((c) => ({ ...c, ...mapPoint(c), r: 1.2 + 2.8 * Math.sqrt(c.seen / most.value), marked: !!props.marked?.has(c.key) }))
    // The biggest under the rest, so every point can be pointed at.
    .sort((a, b) => b.r - a.r),
);
const label = computed(() => `Map of ${props.cities.length} ${props.cities.length === 1 ? "city" : "cities"}: ${props.cities.map((c) => c.name).join(", ")}`);
</script>

<template>
  <figure class="map">
    <svg viewBox="0 6 360 150" role="img" :aria-label="label" preserveAspectRatio="xMidYMid meet">
      <path :d="LAND" class="land" />
      <g v-for="p in points" :key="p.key" class="point" :class="{ marked: p.marked }">
        <title>{{ p.name }}{{ p.country ? `, ${p.country}` : "" }}: {{ p.seen }} h, {{ p.credentials.length }} {{ p.credentials.length === 1 ? "credential" : "credentials" }}</title>
        <circle :cx="p.x" :cy="p.y" :r="p.r" />
      </g>
    </svg>
    <figcaption class="small secondary">Cities are where the forge's geo database places an address, to about 10 km. Land: Natural Earth.</figcaption>
  </figure>
</template>

<style scoped>
.map {
  margin: 0;
}

svg {
  display: block;
  width: 100%;
  height: auto;
  background: var(--color-surface-inset);
  border-radius: var(--radius-md, 6px);
}

.land {
  fill: var(--color-heatmap-empty);
  stroke: var(--color-border-default);
  stroke-width: 0.2;
}

.point circle {
  fill: var(--color-text-link);
  fill-opacity: 0.55;
  stroke: var(--color-surface-page);
  stroke-width: 0.3;
}

.point.marked circle {
  fill: var(--color-attention-text);
  fill-opacity: 0.8;
}

figcaption {
  margin-top: var(--space-1);
}
</style>
