<template>
  <div class="loading" role="status" aria-live="polite"><span class="sr-only">Loading</span><span class="bar" /></div>
</template>

<style scoped>
.loading {
  height: 3px;
  overflow: hidden;
  border-radius: var(--radius-pill);
}

.bar {
  display: block;
  width: 30%;
  height: 100%;
  background: var(--color-accent-bg);
  animation: slide 1s ease-in-out infinite;
}

@keyframes slide {
  from {
    transform: translateX(-100%);
  }
  to {
    transform: translateX(340%);
  }
}

@media (prefers-reduced-motion: reduce) {
  .bar {
    animation: none;
    width: 100%;
    opacity: 0.4;
  }
}
</style>
